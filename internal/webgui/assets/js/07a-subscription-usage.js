"use strict";

// "Could not refresh usage: …" with the server's text localized; the raw
// text is the tooltip.
function subscriptionErrorNode(error) {
  var shown = localizeError(String(error).slice(0, 160));
  var node = el("span", "subscription-window-meta subscription-error", t("subscription.fetchError").replace("{error}", shown.text));
  if (shown.detail) node.title = shown.detail;
  return node;
}
function subscriptionPercent(value) {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 && value <= 100 ? value : null;
}
function subscriptionPercentText(value) {
  var percent = subscriptionPercent(value);
  return percent === null ? "—" : statsFormatter("subscriptionPercent", {maximumFractionDigits: 1}).format(percent) + "%";
}
// A window with no duration, no reset time and no usage above zero carries no
// information: the ChatGPT backend reports such a placeholder "secondary"
// window (used 0 %, window 0 min, reset 0) on plans that have a single limit.
function subscriptionWindowInformative(window) {
  if (!window) return false;
  var seconds = window.window_seconds, used = window.used_percent;
  return (typeof seconds === "number" && seconds > 0) || !!window.resets_at ||
    (typeof used === "number" && Number.isFinite(used) && used > 0);
}
function subscriptionWindowLabel(window) {
  var seconds = window.window_seconds;
  var duration = t(window.id === "secondary" ? "acct.usage.windowAdditional" : "acct.usage.windowUnknown");
  if (seconds > 0) {
    var key = "acct.usage.durationSeconds", n = seconds;
    if (seconds % 86400 === 0) { key = "acct.usage.durationDays"; n /= 86400; }
    else if (seconds % 3600 === 0) { key = "acct.usage.durationHours"; n /= 3600; }
    duration = tnv(key, n, null, fmtInteger(n));
  }
  var family = {seven_day_opus: "Opus", seven_day_sonnet: "Sonnet", seven_day_oauth_apps: "OAuth"}[window.id];
  return family ? family + " · " + duration : duration;
}
// An expired window (reset time passed) has unknown usage: never show its old
// percentage. A merely old snapshot (stale, reset still ahead) stays visible
// and is marked as outdated until the background refresh replaces it.
function subscriptionWindowExpired(window) {
  return !!window.resets_at && !(Date.parse(window.resets_at) > Date.now());
}
function subscriptionWindowUsable(window) { return !subscriptionWindowExpired(window); }
function subscriptionWindowFresh(window) {
  return !window.stale && subscriptionWindowUsable(window);
}
function subscriptionPrimaryWindow(account) {
  var windows = (account.windows || []).filter(subscriptionWindowInformative);
  var primary = function (w) { return w.id === "five_hour" || w.id === "primary"; };
  return windows.find(function (w) { return primary(w) && subscriptionWindowFresh(w); }) ||
    windows.find(function (w) { return subscriptionWindowFresh(w); }) ||
    windows.find(function (w) { return primary(w) && subscriptionWindowUsable(w); }) ||
    windows.find(function (w) { return subscriptionWindowUsable(w); });
}
// True when any logged-in account lacks a current snapshot.
function subscriptionUsageNeedsRefresh(accounts) {
  return (accounts || []).some(function (a) {
    var windows = a.windows || [];
    return !windows.length || windows.some(function (w) { return !subscriptionWindowFresh(w); });
  });
}
// Background quota refresh: single-flight in the page, throttled on the server
// (per account), silent on failure. Statistics re-render only when a snapshot
// actually changed, so rendering never waits for a provider request.
var subscriptionAutoRefresh = {inflight: null, lastAttempt: 0};
function requestSubscriptionUsageRefresh(force) {
  if (subscriptionAutoRefresh.inflight) return subscriptionAutoRefresh.inflight;
  if (!force && Date.now() - subscriptionAutoRefresh.lastAttempt < 60000) return Promise.resolve(false);
  subscriptionAutoRefresh.lastAttempt = Date.now();
  subscriptionAutoRefresh.inflight = jpost("/api/subscription/usage/auto", {force: !!force}).then(function (res) {
    var refreshed = !!(res && res.refreshed);
    if (refreshed) {
      if (typeof renderStats === "function") renderStats();
      if (typeof refreshCostDetails === "function") refreshCostDetails();
    }
    return refreshed;
  }).catch(function () { return false; }).finally(function () { subscriptionAutoRefresh.inflight = null; });
  return subscriptionAutoRefresh.inflight;
}
/* Banked ChatGPT rate-limit resets. Shown per account in the statistics
   (count, nearest expiry, "use reset"), and as a button on the chat's
   usage-limit error and a blocked worker card. Redeeming always needs the
   user's click and one confirmation; the browser keeps one redeem id per
   account until a definitive answer, so a retry never redeems twice. */
var resetCreditAccounts = [];
var resetCreditDetails = Object.create(null);
var resetCreditRedeemIDs = Object.create(null);
var resetCreditLastAuto = "";
function resetCreditCount(account) {
  var n = account && account.reset_credits;
  return typeof n === "number" && n > 0 ? n : 0;
}
// A reset only works while a covered window has less than 80% left.
function resetCreditUsable(account) {
  return (account.windows || []).some(function (w) {
    return subscriptionWindowInformative(w) && subscriptionWindowUsable(w) && typeof w.remaining_percent === "number" && w.remaining_percent < 80;
  });
}
function resetCreditBestAccount() {
  var best = null;
  resetCreditAccounts.forEach(function (a) {
    if (!resetCreditCount(a)) return;
    if (!best || (resetCreditUsable(a) && !resetCreditUsable(best))) best = a;
  });
  return best;
}
function newResetRedeemID() {
  if (typeof crypto === "object" && crypto && typeof crypto.randomUUID === "function") return crypto.randomUUID();
  return "xxxxxxxx-xxxx-4xxx-8xxx-xxxxxxxxxxxx".replace(/x/g, function () { return (Math.random() * 16 | 0).toString(16); });
}
function resetCreditMessage(res) {
  switch (res && res.code) {
    case "reset": return tnv("reset.done", res.windows_reset || 0, {left: res.left || 0});
    case "nothing_to_reset": return t("reset.nothing");
    case "no_credit": return t("reset.noCredit");
    case "already_redeemed": return t("reset.already");
  }
  return t("reset.failed").replace("{error}", String(res && res.code || "?"));
}
// The user's click: one confirmation, then the redeem. Resolves the reply
// code ("" when cancelled or failed).
async function redeemResetCreditFlow(account) {
  var n = resetCreditCount(account);
  if (!n) return "";
  var ok = await appConfirm(tnv("reset.confirm", n), {danger: true, confirmLabel: t("reset.use")});
  if (!ok) return "";
  var label = account.account || "default";
  var id = resetCreditRedeemIDs[label] || (resetCreditRedeemIDs[label] = newResetRedeemID());
  try {
    var res = await jpost("/api/subscription/reset-credits/redeem", {account: label, redeem_request_id: id});
    delete resetCreditRedeemIDs[label]; // a definitive answer: the next redeem is a new one
    delete resetCreditDetails[label];
    toast(resetCreditMessage(res));
    if (typeof requestSubscriptionUsageRefresh === "function") requestSubscriptionUsageRefresh(true);
    if (typeof renderStats === "function") renderStats();
    return res && res.code || "";
  } catch (e) {
    // Kept: a retry sends the same redeem id.
    var shown = localizeError(e);
    toast(t("reset.failed").replace("{error}", shown.text), {detail: shown.detail});
    return "";
  }
}
// The nearest expiry, fetched lazily for an account with credits.
function loadResetCreditDetails(account, node) {
  var label = account.account || "default";
  var cached = resetCreditDetails[label];
  if (cached && Date.now() - cached.at < 300000) { fillResetCreditExpiry(node, cached.next); return; }
  j("/api/subscription/reset-credits?account=" + encodeURIComponent(label)).then(function (d) {
    resetCreditDetails[label] = {at: Date.now(), next: d && d.next_expires_at || ""};
    fillResetCreditExpiry(node, resetCreditDetails[label].next);
  }).catch(function () {});
}
function fillResetCreditExpiry(node, next) {
  if (!node || !next) return;
  var at = new Date(next);
  if (isNaN(at.getTime())) return;
  var when = at.toLocaleDateString(typeof ui === "object" && ui && ui.lang || undefined, {day: "numeric", month: "numeric"});
  node.textContent = node._base + " · " + t("reset.nextExpiry").replace("{date}", when);
}
function renderResetCredits(account) {
  var n = resetCreditCount(account);
  if (!n) return null;
  var row = el("span", "subscription-window-meta reset-credits");
  row.setAttribute("data-patch-key", "reset|" + (account.account || ""));
  var text = el("span", "reset-credits-text");
  text._base = t("reset.count").replace("{n}", String(n));
  text.textContent = text._base;
  row.appendChild(text);
  // One wording everywhere: "Use reset (2 left)".
  var button = el("button", "btn reset-credit-use", t("reset.useCount").replace("{n}", String(n)));
  button.type = "button";
  button.setAttribute("data-reset-account", account.account || "default");
  button._resetAccount = account; // places without loaded statistics (Accounts panel)
  if (!resetCreditUsable(account)) { button.disabled = true; button.title = t("reset.tooEarly"); }
  row.appendChild(button);
  loadResetCreditDetails(account, text);
  return row;
}
// One delegated listener: panel rebuilds never keep stale closures.
if (typeof document === "object" && document && typeof document.addEventListener === "function") {
  document.addEventListener("click", function (event) {
    var button = event.target && event.target.closest && event.target.closest("[data-reset-account]");
    if (!button || button.disabled) return;
    var label = button.getAttribute("data-reset-account");
    var account = resetCreditAccounts.find(function (a) { return (a.account || "default") === label; }) || button._resetAccount;
    if (!account) return;
    button.disabled = true;
    redeemResetCreditFlow(account).then(function (code) {
      if (button._onReset && code === "reset") button._onReset();
      else button.disabled = false;
    });
  });
}
function isUsageLimitText(text) {
  return /usage[ _]limit|limit użycia|subscription limit|usage_limit_reached/i.test(String(text || ""));
}
// "Use reset (2 left)" where the limit stopped a turn or a worker; hidden
// without credits. onReset runs after a successful reset.
// Banked resets exist only for ChatGPT accounts. `hint` (error text, model)
// naming a Claude model means the limit is Claude's: no ChatGPT reset there.
function usageLimitFromClaude(hint) {
  return /\bclaude\b|anthropic/i.test(String(hint || ""));
}
function addResetCreditButton(host, onReset, hint) {
  if (usageLimitFromClaude(hint)) return null;
  var account = resetCreditBestAccount();
  if (!host || !account || host.querySelector(".reset-credit-inline")) return null;
  var button = el("button", "btn reset-credit-inline", t("reset.useCount").replace("{n}", String(resetCreditCount(account))));
  button.type = "button";
  button.setAttribute("data-reset-account", account.account || "default");
  if (!resetCreditUsable(account)) { button.disabled = true; button.title = t("reset.tooEarly"); }
  button._onReset = function () {
    button.textContent = t("reset.doneShort");
    if (onReset) onReset();
  };
  host.appendChild(button);
  return button;
}
// Statistics carry the accounts (for the buttons) and the latest automatic
// reset (a notice once).
function noteResetCreditsStats(accounts, autoReset) {
  resetCreditAccounts = (accounts || []).filter(function (a) { return a.provider_type === "codex"; });
  if (autoReset && autoReset.at && autoReset.at !== resetCreditLastAuto) {
    if (resetCreditLastAuto) toast(t("reset.auto").replace("{n}", String(autoReset.left || 0)));
    resetCreditLastAuto = autoReset.at;
  }
}

function startSubscriptionUsageAutoRefresh() {
  requestSubscriptionUsageRefresh(false);
  setInterval(function () { requestSubscriptionUsageRefresh(false); }, 5 * 60000);
}
function subscriptionCostPrimary(cost) {
  var accounts = cost.subscriptionUsage || [];
  if (!accounts.length) return t("cost.subscriptionValue");
  return accounts.map(function (a) {
    var window = subscriptionPrimaryWindow(a);
    var value = window ? subscriptionPercent(window.remaining_percent) : null;
    var meta = window ? subscriptionWindowLabel(window) + (subscriptionWindowFresh(window) ? "" : " · " + t("acct.usage.stale")) : "";
    return a.provider + " · " + t("subscription.remaining").replace("{value}", subscriptionPercentText(value)) + (meta ? " (" + meta + ")" : "");
  }).join(" · ");
}
function renderSubscriptionWindow(window, compact) {
  var fresh = subscriptionWindowFresh(window), usable = subscriptionWindowUsable(window);
  var root = el("span", "subscription-window" + (fresh ? "" : " stale"));
  root.setAttribute("data-patch-key", String(window.id || ""));
  var remaining = usable ? subscriptionPercent(window.remaining_percent) : null;
  var line = el("span", "subscription-window-line");
  line.appendChild(el("span", "", subscriptionWindowLabel(window)));
  line.appendChild(el("strong", "", t("subscription.remaining").replace("{value}", subscriptionPercentText(remaining))));
  root.appendChild(line);
  if (remaining !== null) {
    var meter = el("span", "subscription-meter");
    meter.setAttribute("role", "meter");
    meter.setAttribute("aria-label", subscriptionWindowLabel(window) + " · " + t("acct.usage.remaining"));
    meter.setAttribute("aria-valuemin", "0"); meter.setAttribute("aria-valuemax", "100"); meter.setAttribute("aria-valuenow", String(remaining));
    var fill = el("span"); fill.style.width = remaining + "%";
    if (remaining < 15) meter.classList.add("low");
    meter.appendChild(fill); root.appendChild(meter);
  }
  // "used 37% · reset in 2 h 14 min · 15:30"
  var parts = [];
  if (!fresh) parts.push(t("acct.usage.stale"));
  if (usable) parts.push(t("subscription.used").replace("{value}", subscriptionPercentText(window.used_percent)));
  parts.push(window.resets_at ? subscriptionResetText(window.resets_at) : t("acct.usage.reset") + ": —");
  root.appendChild(el("span", "subscription-window-meta", parts.join(" · ")));
  return root;
}
// "reset in 2 h 14 min · 15:30" (a date is added when the reset is not today).
function subscriptionResetText(resetsAt, now) {
  var at = new Date(resetsAt), left = at.getTime() - (now || Date.now());
  if (isNaN(at.getTime())) return t("acct.usage.reset") + ": —";
  var minutes = Math.max(0, Math.round(left / 60000));
  var d = Math.floor(minutes / 1440), h = Math.floor((minutes % 1440) / 60), m = minutes % 60;
  var rel = d > 0 ? t("subscription.daysHours").replace("{d}", d).replace("{h}", h) :
    h > 0 ? t("subscription.hoursMinutes").replace("{h}", h).replace("{m}", m) : t("subscription.minutes").replace("{m}", m);
  var lang = typeof ui === "object" && ui && ui.lang || undefined;
  var sameDay = new Date(now || Date.now()).toDateString() === at.toDateString();
  var clock = at.toLocaleString(lang, sameDay ? {hour: "2-digit", minute: "2-digit"} : {day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit"});
  return t("subscription.resetIn").replace("{rel}", rel).replace("{time}", clock);
}
function renderSubscriptionSummary(accounts, compact) {
  var root = el("span", "subscription-summary" + (compact ? " compact" : ""));
  (accounts || []).forEach(function (account) {
    var card = el("span", "subscription-summary-account");
    card.appendChild(el("strong", "subscription-account-name", account.provider + (account.account && account.account !== "default" ? " · " + account.account : "") +
      (account.plan ? " · " + t("subscription.plan").replace("{plan}", String(account.plan)) : "")));
    card.setAttribute("data-patch-key", account.provider + "|" + (account.account || ""));
    var windows = (account.windows || []).filter(function (w) {
      return subscriptionWindowInformative(w) && (!compact || ["primary", "secondary", "five_hour", "seven_day"].indexOf(w.id) >= 0);
    });
    if (!windows.length) card.appendChild(el("span", "subscription-window-meta", t("acct.usage.noSnapshot")));
    windows.forEach(function (w) { card.appendChild(renderSubscriptionWindow(w, compact)); });
    var resets = renderResetCredits(account);
    if (resets) card.appendChild(resets);
    // The last background refresh failed: say so (the bars show the last saved snapshot).
    // A login that can no longer be renewed: the bars are last-known values;
    // the action is a new sign-in (handled by the Claude panel's listener).
    if (account.session_expired) {
      card.appendChild(el("span", "subscription-window-meta subscription-error", t("claude.sessionExpired")));
      // A span acting as a button: the compact summary sits inside the
      // statistics' cost <button>, and its click must not open that too.
      var relogin = el("span", "btn subscription-relogin", t("claude.relogin"));
      relogin.setAttribute("role", "button");
      relogin.setAttribute("tabindex", "0");
      relogin.setAttribute("data-patch-key", "claude-action|relogin");
      var signIn = function (event) {
        if (event.type === "keydown" && event.key !== "Enter" && event.key !== " ") return;
        event.preventDefault();
        event.stopPropagation();
        if (typeof openClaudeLogin === "function") openClaudeLogin();
      };
      relogin.addEventListener("click", signIn);
      relogin.addEventListener("keydown", signIn);
      card.appendChild(relogin);
    } else if (account.error) card.appendChild(subscriptionErrorNode(account.error));
    root.appendChild(card);
  });
  return root;
}

/* In-place updates. A periodic or live refresh must not clear and rebuild a
   panel that already shows data (visible flicker, lost hover/scroll/focus):
   the existing nodes stay and only changed text, attributes and widths are
   written. Only listener-free subtrees are patched; a node whose
   data-patch-key differs is replaced, so keyed controls never keep a stale
   closure for another account. */
function patchDomInPlace(target, source) {
  if (!target || !source) return target || source;
  if (target.nodeType !== source.nodeType || target.nodeName !== source.nodeName ||
      (target.nodeType === 1 && target.getAttribute("data-patch-key") !== source.getAttribute("data-patch-key"))) {
    target.replaceWith(source);
    return source;
  }
  if (target.nodeType !== 1) {
    if (target.nodeValue !== source.nodeValue) target.nodeValue = source.nodeValue;
    return target;
  }
  Array.from(target.attributes).forEach(function (a) { if (!source.hasAttribute(a.name)) target.removeAttribute(a.name); });
  Array.from(source.attributes).forEach(function (a) { if (target.getAttribute(a.name) !== a.value) target.setAttribute(a.name, a.value); });
  if ("disabled" in source && target.disabled !== source.disabled) target.disabled = source.disabled;
  var next = Array.from(source.childNodes);
  next.forEach(function (child, i) {
    var current = target.childNodes[i];
    if (current) patchDomInPlace(current, child); else target.appendChild(child);
  });
  while (target.childNodes.length > next.length) target.removeChild(target.lastChild);
  return target;
}
// Puts `nodes` into `host` in order. A new node whose data-patch-key matches a
// current child of `host` is patched into that child instead, and children
// that stay are never detached (only new nodes are inserted around them).
function reconcileChildren(host, nodes) {
  var keep = new Set();
  var final = nodes.filter(Boolean).map(function (node) {
    var key = node.nodeType === 1 ? node.getAttribute("data-patch-key") : null;
    if (!key) return node;
    var old = Array.from(host.children).find(function (child) {
      return !keep.has(child) && child.getAttribute("data-patch-key") === key;
    });
    if (!old) return node;
    keep.add(old);
    return patchDomInPlace(old, node);
  });
  var wanted = new Set(final);
  Array.from(host.childNodes).forEach(function (child) { if (!wanted.has(child)) child.remove(); });
  final.forEach(function (node, i) {
    var at = host.childNodes[i];
    if (at !== node) host.insertBefore(node, at || null);
  });
  return final;
}
// Update an existing subscription summary in place (or return a new one).
function updateSubscriptionSummary(existing, accounts, compact) {
  var fresh = renderSubscriptionSummary(accounts, compact);
  return existing ? patchDomInPlace(existing, fresh) : fresh;
}
