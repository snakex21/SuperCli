"use strict";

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
    if (result && (result.setup_error || result.scan_error)) toastError(result.setup_error || result.scan_error, {retry: result.provider ? function () { retryClaudeModelScan(result.provider); } : null});
    if (typeof loadModels === "function") await loadModels();
  } catch (e) {
    if (!e || e.name !== "AbortError") toastError(e);
  } finally {
    claudeLogin.busy = false;
    claudeLogin.add = false;
    claudeLogin.account = "";
    claudeLogin.controller = null;
    refreshClaudeAccountViews();
  }
}
// Retry for a model list that failed right after sign-in.
async function retryClaudeModelScan(provider) {
  try {
    var res = await jpost("/api/provider/scan?name=" + encodeURIComponent(provider), {});
    if (res && res.ok === false) {
      toastError(res.error || "", {retry: function () { retryClaudeModelScan(provider); }});
      return;
    }
    toast(tn("prov.modelCount", providerModelCount(res && res.models)));
    if (typeof loadModels === "function") await loadModels();
  } catch (e) {
    toastError(e, {retry: function () { retryClaudeModelScan(provider); }});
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
