"use strict";

/* ═══ stats pane ═══ */

function statRow(label, value) {
  var row = el("div", "stat-row");
  row.appendChild(el("span", "", label));
  var val = el("span", "v", value);
  val.title = value;
  row.appendChild(val);
  return row;
}

function statNumber(value, fallback) {
  var n = Number(value);
  return Number.isFinite(n) ? n : (fallback || 0);
}
function statNullableNumber(value) {
  var n = Number(value);
  return value !== null && value !== "" && Number.isFinite(n) ? n : null;
}
function normalizeWorkerContext(raw) {
  if (!raw || typeof raw !== "object") return null;
  var out = {};
  ["added_messages", "added_bytes", "requests", "message_exposures", "context_bytes"].forEach(function (key) {
    out[key] = Math.max(0, Math.floor(statNumber(raw[key])));
  });
  return Object.keys(out).some(function (key) { return out[key] > 0; }) ? out : null;
}
// Field-by-field merge of a stats response into the last one of the same
// conversation (user rule: a value once shown is only replaced by another
// real value). A missing, null, empty, zero or "unknown" field keeps the
// last value; arrays and objects merge the same way. Turn starts, partial
// and slow responses never blank a row.
// Fields whose 0 means "not known yet" (a turn start, a partial response).
var STATS_ZERO_IS_UNKNOWN = {total: 1, input: 1, output: 1, cached_input: 1, evaluated_input: 1, estimated_used: 1,
  percent: 1, window: 1, tokens_per_second: 1, samples: 1, stream_ms: 1, output_tokens: 1, daily_tokens: 1,
  session_tokens: 1, amount: 1, calls: 1};
function statsEmptyValue(key, value) {
  if (value === null || value === undefined || value === "—") return true;
  if (typeof value === "number") return value === 0 && !!STATS_ZERO_IS_UNKNOWN[key];
  if (value === false) return key === "has_snapshot";
  return false;
}
function mergeStatsRaw(prev, next) {
  if (!prev || typeof prev !== "object" || Array.isArray(prev)) return next;
  if (!next || typeof next !== "object" || Array.isArray(next)) return prev;
  var out = {};
  Object.keys(prev).forEach(function (k) { out[k] = prev[k]; });
  Object.keys(next).forEach(function (k) {
    var a = prev[k], b = next[k];
    if (statsEmptyValue(k, b) && !statsEmptyValue(k, a)) return; // keep the last value
    if (a && b && typeof a === "object" && typeof b === "object" && !Array.isArray(a) && !Array.isArray(b)) out[k] = mergeStatsRaw(a, b);
    else out[k] = b;
  });
  return out;
}
// Last line of defence before the new rows replace the shown ones: a row or
// context line that would turn from a real value into "—" keeps what it
// shows (same conversation only; the caller cleared the panel on a switch).
function statsPlaceholderText(text) {
  text = String(text || "").trim();
  return !text || text === "—" || /(^|[:·/]\s*)—(\s*[/·]|\s*$)/.test(text);
}
function keepShownStatValues(shownBox, nextBox) {
  if (!shownBox || !nextBox || typeof shownBox.querySelectorAll !== "function" || typeof nextBox.querySelectorAll !== "function") return;
  var shown = Object.create(null);
  shownBox.querySelectorAll(".stat-row").forEach(function (row) {
    var label = row.firstChild && row.firstChild.textContent, v = row.querySelector(".v");
    if (label && v && !statsPlaceholderText(v.textContent)) shown[label] = v.textContent;
  });
  nextBox.querySelectorAll(".stat-row").forEach(function (row) {
    var label = row.firstChild && row.firstChild.textContent, v = row.querySelector(".v");
    if (label && v && statsPlaceholderText(v.textContent) && shown[label]) { v.textContent = shown[label]; v.title = shown[label]; }
  });
  var oldActive = shownBox.querySelector(".stats-active-context"), newActive = nextBox.querySelector(".stats-active-context");
  if (oldActive && newActive && statsPlaceholderText(newActive.textContent) && !statsPlaceholderText(oldActive.textContent)) {
    newActive.textContent = oldActive.textContent;
    newActive.title = oldActive.title;
  }
  // The context line and bar: an unknown context never replaces a known one.
  var oldBar = shownBox.querySelector(".ctx-bar"), newBar = nextBox.querySelector(".ctx-bar");
  if (oldBar && !newBar) {
    var notes = Array.from(nextBox.querySelectorAll(".stats-note")).filter(function (n) { return statsPlaceholderText(n.textContent.replace(/^[^:]*:/, "")) || /—\s*\/\s*—/.test(n.textContent); });
    var oldNote = oldBar.nextSibling;
    if (notes.length && oldNote) {
      var at = notes[0];
      at.parentNode.insertBefore(oldBar.cloneNode(true), at);
      at.replaceWith(oldNote.cloneNode(true));
    }
  }
}

// The last raw response per conversation in this page (merged).
var statsLastRaw = Object.create(null);

function normalizeStats(raw) {
  raw = raw || {};
  var session = raw.session || {};
  var tokens = raw.tokens || {};
  var context = raw.context || {};
  var activeContext = raw.active_context || null;
  var breakdown = context.breakdown || {};
  var cost = raw.cost || {};
  var telemetry = raw.telemetry || {};
  var generation = raw.generation_speed || {};
  var generationRate = generation.tokens_per_second;
  var generationKnown = generation.scope === "session" && typeof generationRate === "number" &&
    Number.isFinite(generationRate) && generationRate > 0 && statNumber(generation.samples) > 0 &&
    statNumber(generation.stream_ms) > 0 && statNumber(generation.output_tokens) > 0;
  var input = statNumber(tokens.input);
  var cached = statNumber(tokens.cached_input);
  var output = statNumber(tokens.output);
  var total = Object.prototype.hasOwnProperty.call(tokens, "total")
    ? statNumber(tokens.total) : statNumber(raw.session_tokens, input + output);
  return {
    model: raw.model || session.model || activeModelID || "",
    dailyTokens: statNumber(raw.daily_tokens),
    session: {
      id: session.id || "", title: session.title || "", provider: session.provider || "",
      providerType: session.provider_type || "", model: session.model || raw.model || activeModelID || "",
      createdAt: session.created_at || "", updatedAt: session.updated_at || "",
      messages: statNumber(session.messages), userMessages: statNumber(session.user_messages),
      assistantMessages: statNumber(session.assistant_messages), toolMessages: statNumber(session.tool_messages),
      toolCalls: statNumber(session.tool_calls),
    },
    tokens: {
      input: input, evaluatedInput: Object.prototype.hasOwnProperty.call(tokens, "evaluated_input")
        ? statNumber(tokens.evaluated_input) : Math.max(0, input - cached),
      cachedInput: cached, output: output, reasoning: statNumber(tokens.reasoning), total: total,
      hasCached: !!tokens.has_cached || cached > 0, hasReasoning: !!tokens.has_reasoning || statNumber(tokens.reasoning) > 0,
    },
    context: {
      window: statNumber(context.window), estimatedUsed: statNumber(context.estimated_used),
      percent: Math.max(0, Math.min(100, statNumber(context.percent))),
      hasSnapshot: Object.prototype.hasOwnProperty.call(context, "has_snapshot")
        ? !!context.has_snapshot : statNumber(context.estimated_used) > 0,
      windowSource: String(context.window_source || ""),
      breakdown: {
        user: statNumber(breakdown.user), assistant: statNumber(breakdown.assistant),
        tools: statNumber(breakdown.tools), other: statNumber(breakdown.other),
      },
    },
    activeContext: activeContext ? {
      model: activeContext.model || "", provider: activeContext.provider || "", providerType: activeContext.provider_type || "",
      window: statNumber(activeContext.window), windowSource: String(activeContext.window_source || ""),
    } : null,
    usageLimits: Array.isArray(raw.usage_limits) ? raw.usage_limits : [],
    // Provider types of the conversation's calls and workers (e.g. codex
    // workers under a Claude coordinator): their plan bars show too.
    providerTypesUsed: Array.isArray(raw.provider_types_used) ? raw.provider_types_used : [],
    autoReset: raw.auto_reset || null,
    cost: {
      subscriptionUsage: Array.isArray(raw.subscription_usage) ? raw.subscription_usage : [],
      state: String(cost.state || "unknown").toLowerCase(), amount: statNullableNumber(cost.amount),
      currency: cost.currency || "USD", source: String(cost.source || ""), estimated: !!cost.estimated,
      pricingCurrency: cost.pricing_currency || "USD",
      partial: !!cost.partial, calls: statNumber(cost.calls), unknownCalls: statNumber(cost.unknown_calls),
      includedCalls: statNumber(cost.included_calls), inputPerMillion: statNullableNumber(cost.input_per_million),
      cachedInputPerMillion: statNullableNumber(cost.cached_input_per_million),
      outputPerMillion: statNullableNumber(cost.output_per_million),
      cacheDiscountKnown: !!cost.cache_discount_known, manual: !!cost.manual,
      ratesPending: !!cost.rates_pending,
      ratesPendingKnown: Object.prototype.hasOwnProperty.call(cost, "rates_pending"),
      ratesGeneration: Object.prototype.hasOwnProperty.call(cost, "rates_generation") ? cost.rates_generation : null,
    },
    pricing: raw.pricing ? normalizeStats({cost: raw.pricing}).cost : null,
    lastTurn: raw.last_turn && raw.last_turn.ev ? raw.last_turn : null,
    generationSpeed: {
      scope: "session", rate: generationKnown ? generationRate : null,
      samples: statNumber(generation.samples), calls: statNumber(generation.calls),
      streamMS: statNumber(generation.stream_ms), outputTokens: statNumber(generation.output_tokens),
    },
    telemetry: {
	  contextUsage: normalizeContextUsage(telemetry.context_usage),
      scope: telemetry.scope || "",
      workerContext: normalizeWorkerContext(telemetry.worker_context),
      samples: statNumber(telemetry.samples), steps: statNumber(telemetry.steps),
      durationMS: statNumber(telemetry.duration_ms), averageMS: statNumber(telemetry.average_ms),
      modelMS: statNumber(telemetry.model_ms), toolsMS: statNumber(telemetry.tools_ms),
      cliMS: statNumber(telemetry.cli_ms), persistMS: statNumber(telemetry.persist_ms),
      modelCalls: statNumber(telemetry.model_calls), helperCalls: statNumber(telemetry.helper_calls),
      auxCalls: statNumber(telemetry.aux_calls), auxMS: statNumber(telemetry.aux_ms),
      auxShare: statNumber(telemetry.aux_share),
      offTurnCalls: statNumber(telemetry.off_turn_calls), offTurnMS: statNumber(telemetry.off_turn_ms),
      failedCalls: statNumber(telemetry.failed_calls), canceledCalls: statNumber(telemetry.canceled_calls),
      toolFailures: statNumber(telemetry.tool_failures), bottleneck: telemetry.bottleneck || "",
      bottleneckShare: statNumber(telemetry.bottleneck_share),
      signals: Array.isArray(telemetry.signals) ? telemetry.signals : [],
      tools: Array.isArray(telemetry.tools) ? telemetry.tools : [],
    },
  };
}

function normalizeContextUsage(raw) {
  if (!raw || typeof raw !== "object") return null;
  var out = {sources: [], reasons: []};
  ["measured_calls", "logical_calls", "traced_calls", "text_bytes", "known_bytes", "tool_definition_exposures", "schema_bytes"].forEach(function (key) {
    out[key] = Math.max(0, Math.floor(statNumber(raw[key])));
  });
  out.known_bytes = Math.min(out.text_bytes, out.known_bytes);
  ["human", "worker_notification", "task_result", "tool_result", "memory", "runtime", "goal_state", "instructions", "model", "unknown"].forEach(function (source) {
    var value = raw.sources && raw.sources[source];
    if (!value || typeof value !== "object") return;
    var row = {source: source};
    ["added_items", "added_bytes", "exposures", "text_bytes", "calls"].forEach(function (key) { row[key] = Math.max(0, Math.floor(statNumber(value[key]))); });
    out.sources.push(row);
  });
  ["user_input", "tool_results", "resume", "transport_retry", "context_retry", "failover", "worker_delivery", "delegation", "unknown"].forEach(function (reason) {
    var count = Math.max(0, Math.floor(statNumber(raw.reasons && raw.reasons[reason])));
    if (count) out.reasons.push({reason: reason, calls: count});
  });
  return out.sources.length || out.measured_calls ? out : null;
}
function statsURL() {
  return "/api/stats" + (activeSessionID ? "?session=" + encodeURIComponent(activeSessionID) : "");
}
function normalizedCostState(cost) {
  if (cost && cost.partial) return "partial";
  var state = cost && cost.state || "unknown";
  return ["estimated", "manual", "subscription", "local", "free", "unknown"].indexOf(state) >= 0 ? state : "unknown";
}
function costStateLabel(cost) { return t("cost." + normalizedCostState(cost)); }
function costSourceLabel(source) {
  if (!source) return "";
  var key = "cost.source." + source;
  var label = t(key);
  return label === key ? source : label;
}
function costPrimary(cost) {
  var state = normalizedCostState(cost);
  if ((state === "estimated" || state === "manual" || state === "partial") && cost.amount !== null) {
    return (state === "manual" ? "" : "~") + fmtMoney(cost.amount, cost.currency);
  }
  if (state === "subscription") return subscriptionCostPrimary(cost);
  if (state === "local") return t("cost.localValue");
  if (state === "free") return t("cost.freeValue");
  if (cost.source === "fx_missing") return t("cost.fxMissingValue");
  if (state === "partial") return t("cost.partialValue");
  return t("cost.unknownValue");
}
function costMeta(cost) {
  // "Runs locally", "Free" and "No price data" already say the state: no
  // second label repeating it.
  if (["local", "free", "unknown"].indexOf(normalizedCostState(cost)) >= 0 && cost.source !== "fx_missing") return "";
  var parts = [costStateLabel(cost)];
  var source = costSourceLabel(cost.source);
  if (source && ["estimated", "manual", "partial"].indexOf(normalizedCostState(cost)) >= 0) parts.push(source);
  return parts.join(" · ");
}
function costCoverage(cost) {
  var parts = [];
  if (cost.unknownCalls) parts.push(fmtCountLabel(cost.unknownCalls, "cost.unknownCalls"));
  if (cost.includedCalls) parts.push(fmtCountLabel(cost.includedCalls, "cost.includedCalls"));
  return parts.join(" · ");
}
function fmtCountLabel(value, baseKey) {
  var category = "other";
  try { category = new Intl.PluralRules(statsLocale()).select(value); } catch (e) {}
  var key = baseKey + "." + category;
  var label = t(key);
  if (label === key) label = t(baseKey + ".other");
  return fmtInteger(value) + " " + label;
}
function appendCompactContext(parent, context) {
  context = context || {};
  var label = context.hasSnapshot ? t("stats.ctx") : t("stats.currentContext");
  var hasWindow = context.window > 0;
  var fallbackWindow = String(context.windowSource || "").indexOf("fallback") === 0;
  var limit = hasWindow ? (fallbackWindow ? "~" : "") + fmtCompactNumber(context.window) : "—";
  if (!hasWindow || context.hasSnapshot === false || context.estimatedUsed == null) {
    var used = context.hasSnapshot === false || context.estimatedUsed == null
      ? "—" : fmtCompactNumber(context.estimatedUsed);
    var note = el("div", "stats-note", label + ": " + used + " / " +
      limit);
    if (context.hasSnapshot === false || context.estimatedUsed == null) note.title = t("usage.contextEmpty");
    parent.appendChild(note);
    return;
  }
  var pct = Math.max(0, Math.min(100, context.percent));
  var bar = el("div", "ctx-bar");
  bar.setAttribute("role", "progressbar");
  bar.setAttribute("aria-label", label);
  bar.setAttribute("aria-valuemin", "0");
  bar.setAttribute("aria-valuemax", "100");
  bar.setAttribute("aria-valuenow", String(pct));
  bar.setAttribute("aria-valuetext", pct + "% · " + fmtInteger(context.estimatedUsed) + " / " +
    (fallbackWindow ? "~" : "") + fmtInteger(context.window));
  var fill = el("div");
  fill.style.width = pct + "%";
  bar.appendChild(fill);
  parent.appendChild(bar);
  parent.appendChild(el("div", "stats-note", label + ": " + pct + "% · " +
    fmtCompactNumber(context.estimatedUsed) + " / " + limit));
}
function appendActiveContext(parent, active, context, session) {
  if (!active) return;
  // The previous request keeps its own denominator. Only a distinct selected
  // model/profile/budget needs a second line; it has no invented usage percent.
  if (context && (context.hasSnapshot === false || (session &&
    active.model === session.model && active.provider === session.provider && active.window === context.window))) return;
  var limit = active.window > 0 ?
    (active.windowSource.indexOf("fallback") === 0 ? "~" : "") + fmtCompactNumber(active.window) : "";
  var note = el("div", "stats-note stats-active-context", t("stats.contextWindow") + ": " +
    modelDisplayName(active.model) + (limit ? " · " + limit : ""));
  note.title = (active.provider ? active.provider + " / " : "") + modelDisplayName(active.model) +
    " · " + (active.window > 0 ? fmtInteger(active.window) : "—");
  parent.appendChild(note);
}
// Subscription accounts relevant to a mixed conversation: those used by its
// calls or selected for the next request (e.g. API first, then Claude/ChatGPT).
function subscriptionAccountsFor(accounts, providerTypes) {
  return (accounts || []).filter(function (a) { return a.provider_type && providerTypes.indexOf(a.provider_type) >= 0; });
}
function appendSidebarCost(parent, cost, providerTypes) {
  var state = normalizedCostState(cost);
  var sessionID = activeSessionID;
  var block = el("button", "side-cost cost-state-" + state);
  block.type = "button";
  // Keyed so a refresh patches the shown block in place (no flicker); the
  // click target is read from the node, so a patched block opens current data.
  block.setAttribute("data-patch-key", "side-cost");
  block.title = t("cost.openDetails");
  block.setAttribute("aria-label", t("cost.openDetails") + ": " + costPrimary(cost));
  block.setAttribute("aria-haspopup", "dialog");
  block.appendChild(i18nEl("span", "side-cost-label", state === "subscription" ? "subscription.usage" : "stats.totalCost"));
  block.appendChild(el("span", "side-cost-value" + (cost.amount === null ? " text" : ""), costPrimary(cost)));
  if (state === "subscription" && cost.subscriptionUsage && cost.subscriptionUsage.length) {
    block.appendChild(renderSubscriptionSummary(cost.subscriptionUsage, true));
  } else {
    var meta = costMeta(cost);
    if (meta) block.appendChild(el("span", "side-cost-meta", meta));
    var mixed = subscriptionAccountsFor(cost.subscriptionUsage, providerTypes || []);
    if (mixed.length) block.appendChild(renderSubscriptionSummary(mixed, true));
  }
  var coverage = costCoverage(cost);
  if (coverage) block.appendChild(el("span", "side-cost-coverage", coverage));
  if (cost.ratesPending) block.appendChild(i18nEl("span", "side-cost-meta", "cost.pending"));
  block.costOpen = function () { if (state === "subscription") openPanel("usage"); else openCostDetails(sessionID); };
  block.addEventListener("click", function () { block.costOpen(); });
  parent.appendChild(block);
}

function appendSidebarUsage(parent, tokens) {
  var sessionID = activeSessionID;
  var row = el("button", "stat-row stat-action stats-usage-button");
  row.type = "button";
  row.title = t("usage.openDetails");
  row.setAttribute("aria-label", t("usage.openDetails") + ": " + fmtInteger(tokens.total));
  row.setAttribute("aria-haspopup", "dialog");
  row.appendChild(i18nEl("span", "", "stats.totalTokens"));
  row.appendChild(el("span", "v", fmtCompactNumber(tokens.total)));
  row.addEventListener("click", function () { openUsageDetails(sessionID); });
  parent.appendChild(row);
}
function usagePurposeLabel(purpose) {
  var key = "usage.purpose." + purpose, translated = t(key);
  return translated === key ? purpose || "—" : translated + " (" + purpose + ")";
}
function usageCoverage(reported, calls) {
  return tnv("usage.coverage", calls, {n: fmtInteger(reported)}, fmtInteger(calls), "calls");
}
function appendUsageCells(tr, row) {
  var calls = statNumber(row.calls);
  ["input", "cached_input", "output", "reasoning", "calls", "total"].forEach(function (key) {
    var subset = key === "cached_input" || key === "reasoning";
    var known = !subset || !!row[key === "cached_input" ? "has_cached" : "has_reasoning"];
    var reported = statNumber(row[key === "cached_input" ? "cached_reported_calls" : "reasoning_reported_calls"]);
    var partial = subset && known && reported < calls;
    var td = el("td", "cost-details-number", known ? fmtInteger(row[key]) + (partial ? "*" : "") : "—");
    if (subset) {
      td.title = known ? usageCoverage(reported, calls) : t("usage.unreported");
      td.setAttribute("aria-label", td.textContent + "; " + td.title);
    }
    tr.appendChild(td);
  });
}
function appendUsageToolEstimate(parent, row) {
  if (!row.context_tool_estimate_known || row.context_estimate_source !== "request-shape") return;
  var estimate = el("p", "cost-details-caption", tnv("usage.toolEstimate",
    row.context_tool_estimate, null, fmtInteger(row.context_tool_estimate)));
  estimate.title = usageCoverage(row.context_estimate_calls, row.calls);
  estimate.setAttribute("aria-label", estimate.textContent + "; " + estimate.title);
  parent.appendChild(estimate);
}
function usageTableHeader(modelColumn) {
  var header = el("tr");
  [modelColumn, "stats.inputTokens", "stats.cachedInput", "stats.outputTokens", "stats.reasoningTokens", "stats.calls", "stats.totalTokens"].forEach(function (key) {
    var th = i18nEl("th", "", key); th.setAttribute("scope", "col");
    header.appendChild(th);
  });
  return header;
}
function appendUsageOutputCharts(parent, rows) {
  if (!rows.length) return;
  var charts = el("section", "usage-output-charts");
  charts.setAttribute("aria-label", t("usage.outputChart"));
  charts.appendChild(i18nEl("h3", "usage-chart-title", "usage.outputChart"));
  charts.appendChild(i18nEl("p", "cost-details-caption", "usage.outputChartNote"));
  rows.forEach(function (row) {
    var item = el("div", "usage-output-chart");
    var heading = el("div", "usage-chart-heading");
    var identity = el("div", "usage-chart-model", modelDisplayName(row.model));
    identity.appendChild(el("span", "cost-details-caption", row.provider || "—"));
    heading.appendChild(identity);
    var output = Math.max(0, statNumber(row.output));
    var known = !!row.has_reasoning;
    var reasoning = known ? Math.min(output, Math.max(0, statNumber(row.reasoning))) : 0;
    var remaining = output - reasoning;
    heading.appendChild(el("span", "usage-chart-total", t("stats.outputTokens") + ": " + fmtInteger(output)));
    item.appendChild(heading);
    var thinkingText = t("usage.reportedThinking") + ": " + (known ? fmtInteger(reasoning) : "—");
    var remainingText = t("usage.remainingOutput") + ": " + fmtInteger(remaining);
    var coverage = known ? usageCoverage(row.reasoning_reported_calls, row.calls) : t("usage.unreported");
    var bar = el("div", "usage-chart-bar" + (known ? "" : " usage-chart-unknown"));
    bar.setAttribute("role", "img");
    bar.setAttribute("aria-label", thinkingText + "; " + remainingText + "; " + coverage);
    var thinking = el("span", "usage-chart-thinking"), rest = el("span", "usage-chart-remaining");
    thinking.style.width = (output ? reasoning / output * 100 : 0) + "%";
    rest.style.width = (output ? remaining / output * 100 : 0) + "%";
    thinking.setAttribute("aria-hidden", "true"); rest.setAttribute("aria-hidden", "true");
    bar.appendChild(thinking); bar.appendChild(rest); item.appendChild(bar);
    var legend = el("div", "usage-chart-legend");
    legend.appendChild(el("span", "usage-chart-thinking-label", thinkingText));
    legend.appendChild(el("span", "usage-chart-remaining-label", remainingText));
    item.appendChild(legend);
    if (!known || statNumber(row.reasoning_reported_calls) < statNumber(row.calls))
      item.appendChild(el("p", "cost-details-caption usage-chart-coverage", coverage));
    charts.appendChild(item);
  });
  parent.appendChild(charts);
}
function appendUsageTiming(parent, row, compact) {
  if (!row.has_timing || statNumber(row.timing_reported_calls) < 1) return;
  var timing = el("div", "usage-timing" + (compact ? " usage-timing-compact" : ""));
  timing.appendChild(el("div", "usage-timing-total", t("usage.modelTime") + ": " + fmtDuration(Math.max(0, statNumber(row.duration_ms)))));
  if (statNumber(row.timing_reported_calls) < statNumber(row.calls))
    timing.appendChild(el("p", "cost-details-caption", usageCoverage(row.timing_reported_calls, row.calls)));
  var phasesKnown = statNumber(row.ttft_reported_calls) > 0 && statNumber(row.stream_reported_calls) > 0;
  if (phasesKnown) {
    var waiting = Math.max(0, statNumber(row.ttft_ms)), stream = Math.max(0, statNumber(row.stream_ms));
    var waitingText = t("usage.firstOutputWait") + ": " + fmtDuration(waiting);
    var streamText = t("usage.responseStream") + ": " + fmtDuration(stream);
    var coverage = usageCoverage(row.stream_reported_calls, row.calls);
    if (!compact) {
      var bar = el("div", "usage-chart-bar usage-time-bar");
      bar.setAttribute("role", "img"); bar.setAttribute("aria-label", waitingText + "; " + streamText + "; " + coverage);
      var waitPart = el("span", "usage-chart-thinking"), streamPart = el("span", "usage-chart-remaining");
      var measured = waiting + stream;
      waitPart.style.width = (measured ? waiting / measured * 100 : 0) + "%";
      streamPart.style.width = (measured ? stream / measured * 100 : 0) + "%";
      waitPart.setAttribute("aria-hidden", "true"); streamPart.setAttribute("aria-hidden", "true");
      bar.appendChild(waitPart); bar.appendChild(streamPart); timing.appendChild(bar);
    }
    var legend = el("div", "usage-chart-legend");
    legend.appendChild(el("span", compact ? "" : "usage-chart-thinking-label", waitingText));
    legend.appendChild(el("span", compact ? "" : "usage-chart-remaining-label", streamText));
    timing.appendChild(legend);
    if (stream >= 1) timing.appendChild(el("div", "cost-details-caption usage-stream-speed", t("usage.streamSpeed") + ": " +
      fmtDecimal1(Math.max(0, statNumber(row.stream_output_tokens)) * 1000 / stream) + " tok/s"));
    if (statNumber(row.stream_reported_calls) < statNumber(row.calls) &&
        statNumber(row.stream_reported_calls) !== statNumber(row.timing_reported_calls))
      timing.appendChild(el("p", "cost-details-caption", coverage));
  }
  parent.appendChild(timing);
}
function renderUsageDetails(data) {
  var body = el("div", "cost-details-body usage-details-body"), totals = data.totals || {};
  var rows = Array.isArray(data.rows) ? data.rows : [];
  var hasLegacy = statNumber(totals.legacy_records) > 0 || rows.some(function (row) {
    return statNumber(row.legacy_records) > 0 || (Array.isArray(row.purposes) && row.purposes.some(function (purpose) {
      return purpose.purpose === "legacy" || statNumber(purpose.legacy_records) > 0;
    }));
  });
  body.appendChild(el("div", "cost-details-total", t("stats.totalTokens") + ": " + fmtInteger(totals.total)));
  // The notes explain table values: shown only when there is a table.
  if (rows.length) {
    body.appendChild(i18nEl("p", "cost-details-caption", "usage.partsNote"));
    body.appendChild(i18nEl("p", "cost-details-caption", "usage.unreported"));
    body.appendChild(i18nEl("p", "cost-details-caption", "usage.partialNote"));
  }
  if (hasLegacy) body.appendChild(i18nEl("p", "cost-details-caption usage-legacy-note", "usage.legacyNote"));
  appendUsageOutputCharts(body, rows);
  if (rows.some(function (row) { return row.has_timing; })) body.appendChild(i18nEl("p", "cost-details-caption", "usage.timingNote"));
  if (!rows.length) body.appendChild(i18nEl("div", "usage-empty", "cost.empty"));
  else {
    var scroll = el("div", "cost-details-scroll"); scroll.tabIndex = 0;
    scroll.setAttribute("role", "region"); scroll.setAttribute("aria-label", t("usage.detailsTitle"));
    var table = el("table", "cost-details-table usage-details-table");
    var head = el("thead"); head.appendChild(usageTableHeader("stats.model")); table.appendChild(head);
    var tbody = el("tbody");
    rows.forEach(function (row) {
      var tr = el("tr"), identity = el("th", "cost-details-model", modelDisplayName(row.model));
      identity.setAttribute("scope", "row");
      identity.appendChild(el("span", "cost-details-caption", row.provider || "—"));
      tr.appendChild(identity); appendUsageCells(tr, row); tbody.appendChild(tr);
      var purposes = Array.isArray(row.purposes) ? row.purposes : [];
      if (purposes.length || row.has_timing || (row.context_tool_estimate_known && row.context_estimate_source === "request-shape")) {
        var detailRow = el("tr", "usage-purpose-row"), cell = el("td"); cell.setAttribute("colspan", "7");
        if (purposes.length) {
          var details = el("details", "cost-details-rates usage-purpose-details");
          details.appendChild(i18nEl("summary", "", "usage.purposes"));
          var purposeTable = el("table", "cost-details-table usage-purpose-table");
          var purposeHead = el("thead"); purposeHead.appendChild(usageTableHeader("usage.purposes")); purposeTable.appendChild(purposeHead);
          var purposeBody = el("tbody");
          purposes.forEach(function (purpose) {
            var line = el("tr"), label = el("th", "", usagePurposeLabel(purpose.purpose));
            label.setAttribute("scope", "row"); appendUsageTiming(label, purpose, true);
            line.appendChild(label); appendUsageCells(line, purpose);
            purposeBody.appendChild(line);
          });
          purposeTable.appendChild(purposeBody); details.appendChild(purposeTable); cell.appendChild(details);
        }
        appendUsageTiming(cell, row, false); appendUsageToolEstimate(cell, row);
        detailRow.appendChild(cell); tbody.appendChild(detailRow);
      }
    });
    table.appendChild(tbody); scroll.appendChild(table); body.appendChild(scroll);
  }
  if (rows.length !== 1) appendUsageToolEstimate(body, totals);
  var unattributed = data.legacy_unattributed || {};
  if (statNumber(unattributed.total) > 0) body.appendChild(el("p", "cost-details-caption", tnv("usage.unattributed",
    unattributed.total, null, fmtInteger(unattributed.total))));
  var gap = data.legacy_gap || {};
  if (statNumber(gap.total) > 0) body.appendChild(el("p", "cost-details-caption usage-gap-note", tnv("usage.legacyGap",
    gap.total, null, fmtInteger(gap.total))));
  return body;
}
var usageDetailsState = null;
function refreshUsageDetails() {
  return usageDetailsState ? usageDetailsState.refresh() : Promise.resolve();
}
function openUsageDetails(sessionID) {
  if (activeAppDialog) activeAppDialog(null);
  var previousFocus = document.activeElement;
  var overlay = el("div", "app-dialog-overlay usage-details-overlay"), panel = el("div", "app-dialog cost-details-dialog usage-details-dialog");
  panel.setAttribute("role", "dialog"); panel.setAttribute("aria-modal", "true"); panel.setAttribute("aria-labelledby", "usage-details-title");
  var title = i18nEl("h2", "app-dialog-title", "usage.detailsTitle"); title.id = "usage-details-title"; panel.appendChild(title);
  var scopeLabel = el("label", "cost-details-scope"); scopeLabel.appendChild(i18nEl("span", "", "cost.scope"));
  var scope = el("select", "field-select");
  [["session", "cost.scope.session"], ["all", "cost.scope.all"]].forEach(function (choice) {
    var option = i18nEl("option", "", choice[1]); option.value = choice[0]; option.disabled = choice[0] === "session" && !sessionID; scope.appendChild(option);
  });
  scope.value = sessionID ? "session" : "all"; scopeLabel.appendChild(scope); panel.appendChild(scopeLabel);
  var content = el("div"); content.setAttribute("aria-live", "polite"); panel.appendChild(content);
  var actions = el("div", "app-dialog-actions"), refresh = i18nEl("button", "btn", "common.refresh"), close = i18nEl("button", "btn", "common.close");
  refresh.type = "button"; close.type = "button"; actions.appendChild(refresh); actions.appendChild(close); panel.appendChild(actions);
  overlay.appendChild(panel); document.body.appendChild(overlay);
  var state = {closed: false, seq: 0, request: null, refresh: load}; usageDetailsState = state;
  function finish() {
    if (state.closed) return;
    state.closed = true; state.seq++;
    if (state.request) state.request.abort();
    document.removeEventListener("keydown", onKeyDown, true); overlay.remove();
    if (usageDetailsState === state) usageDetailsState = null;
    if (activeAppDialog === finish) activeAppDialog = null;
    var fallback = $("#stats-block .stats-usage-button");
    if (previousFocus && previousFocus.isConnected) previousFocus.focus(); else if (fallback) fallback.focus();
  }
  function onKeyDown(event) {
    if (event.key === "Escape") { event.preventDefault(); event.stopImmediatePropagation(); finish(); }
    else if (event.key === "Tab") {
      var controls = Array.from(panel.querySelectorAll("button:not([disabled]), select, summary, [tabindex='0']"));
      var first = controls[0], last = controls[controls.length - 1];
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
      else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
    }
  }
  function current(seq, requestScope) {
    if (state.closed || state.seq !== seq || scope.value !== requestScope) return false;
    if (requestScope === "session" && activeSessionID !== sessionID) { finish(); return false; }
    return true;
  }
  async function load() {
    if (state.closed) return;
    var seq = ++state.seq, requestScope = scope.value;
    if (state.request) state.request.abort(); state.request = new AbortController();
    if (!current(seq, requestScope)) return;
    if (content.contains(document.activeElement) || document.activeElement === refresh) scope.focus();
    content.replaceChildren(i18nEl("div", "usage-loading", "common.loading")); content.setAttribute("aria-busy", "true"); refresh.disabled = true;
    try {
      var data = await j("/api/usage" + (requestScope === "session" ? "?session=" + encodeURIComponent(sessionID) : ""), {signal: state.request.signal});
      if (current(seq, requestScope)) content.replaceChildren(renderUsageDetails(data));
    } catch (error) {
      if (current(seq, requestScope)) content.replaceChildren(errorEl("div", "usage-empty", error, t("common.error")));
    } finally {
      if (!state.closed && seq === state.seq) { content.setAttribute("aria-busy", "false"); refresh.disabled = false; }
    }
  }
  activeAppDialog = finish; document.addEventListener("keydown", onKeyDown, true);
  close.addEventListener("click", finish); refresh.addEventListener("click", load); scope.addEventListener("change", load);
  overlay.addEventListener("mousedown", function (event) { if (event.target === overlay) finish(); });
  close.focus(); return load();
}

var costDetailsState = null;
var costRatesReadyMemo = Object.create(null), costRatesReadyKeys = [];
var costRatesLegacyPending = false, costRatesLegacyGeneration = 0;
function costRatesGenerationKey(generation) {
  return generation !== null && generation !== undefined ? "generation:" + String(generation) :
    "legacy:" + costRatesLegacyGeneration;
}
function notifyCostRatesReady(entry) {
  if (!entry.ready) return;
  var hud = entry.hud && !entry.hudDelivered && entry.hud();
  var popup = entry.popup && !entry.popupDelivered && entry.popup();
  if (hud) entry.hudDelivered = true;
  if (popup) entry.popupDelivered = true;
  if (hud || popup) renderStats();
  if (popup) refreshCostDetails();
}
function waitCostRatesReady(generation) {
  var key = costRatesGenerationKey(generation), entry = costRatesReadyMemo[key];
  if (entry) return entry.promise || Promise.resolve(entry.ready);
  entry = {ready: false, promise: null};
  costRatesReadyMemo[key] = entry; costRatesReadyKeys.push(key);
  // Retain recent completed generations for stale-response protection, while
  // bounding long-running UI memory and never evicting an active waiter.
  if (costRatesReadyKeys.length > 16) {
    costRatesReadyKeys.slice().forEach(function (oldKey) {
      if (costRatesReadyKeys.length > 16 && oldKey !== key && !costRatesReadyMemo[oldKey].promise) {
        delete costRatesReadyMemo[oldKey]; costRatesReadyKeys.splice(costRatesReadyKeys.indexOf(oldKey), 1);
      }
    });
  }
  entry.promise = j("/api/costs/ready").then(function (response) {
    entry.ready = !!(response && response.ok === true);
    return entry.ready;
  }, function () {
    return false; // No automatic retry after timeout, cancellation or error.
  }).finally(function () {
    entry.promise = null;
    notifyCostRatesReady(entry);
    entry.hud = null; entry.popup = null;
  });
  return entry.promise;
}
function observeCostRatesPending(pending, generation, kind, isCurrent) {
  // Missing fields on an older server are not an observed idle cycle.
  if (pending === null || pending === undefined) return;
  if (generation === null || generation === undefined) {
    if (!pending && costRatesLegacyPending) costRatesLegacyGeneration++;
    costRatesLegacyPending = pending;
  }
  if (!pending) return;
  var promise = waitCostRatesReady(generation);
  var entry = costRatesReadyMemo[costRatesGenerationKey(generation)];
  entry[kind] = isCurrent;
  if (!entry.promise) {
    // A report captured just before completion may arrive afterwards. Notify
    // its still-current consumer once, without issuing another ready request.
    notifyCostRatesReady(entry);
    entry.hud = null; entry.popup = null;
  }
  return promise;
}
function costRatesContextKey() {
  return JSON.stringify([activeSessionID, activeModelID, typeof activeProviderID === "string" ? activeProviderID : ""]);
}
function refreshCostDetails() {
  if (costDetailsState) return costDetailsState.refresh();
  return Promise.resolve();
}
function costDetailsTokens(row) {
  return t("stats.inputTokens") + ": " + fmtInteger(row.input) + " · " +
    t("stats.cachedInput") + ": " + fmtInteger(row.cached_input) + " · " +
    t("stats.outputTokens") + ": " + fmtInteger(row.output) + " · " +
    t("stats.reasoningTokens") + ": " + fmtInteger(row.reasoning);
}
function renderCostDetails(data, fetchRates) {
  var body = el("div", "cost-details-body");
  var rows = Array.isArray(data.rows) ? data.rows : [];
  var total = normalizeStats({cost: data.total, subscription_usage: data.subscription_usage}).cost;
  total.currency = data.currency || total.currency;
  var summary = el("div", "cost-details-total", t(normalizedCostState(total) === "subscription" ? "subscription.usage" : "stats.totalCost") + ": " + costPrimary(total));
  var totalMeta = costMeta(total);
  if (totalMeta) summary.appendChild(el("span", "cost-details-caption", totalMeta));
  body.appendChild(summary);
  if (total.state === "subscription") body.appendChild(renderSubscriptionSummary(total.subscriptionUsage || []));
  else {
    var usedTypes = rows.map(function (row) { return row.provider_type || ""; });
    var mixedAccounts = subscriptionAccountsFor(total.subscriptionUsage, usedTypes);
    if (mixedAccounts.length) body.appendChild(renderSubscriptionSummary(mixedAccounts));
  }
  if (!rows.length) body.appendChild(i18nEl("div", "usage-empty", "cost.empty"));
  else {
    var scroll = el("div", "cost-details-scroll");
    scroll.tabIndex = 0;
    scroll.setAttribute("role", "region");
    scroll.setAttribute("aria-label", t("cost.detailsTitle"));
    var table = el("table", "cost-details-table");
    var head = el("thead"), header = el("tr");
    ["stats.model", "stats.totalTokens", "cost.apiCalls", total.state === "subscription" ? "subscription.usage" : "stats.totalCost"].forEach(function (key) {
      var cell = i18nEl("th", "", key);
      cell.setAttribute("scope", "col");
      if (key === "cost.apiCalls") cell.title = t("cost.callsHint");
      header.appendChild(cell);
    });
    head.appendChild(header); table.appendChild(head);
    var tbody = el("tbody");
    rows.forEach(function (row) {
      var tr = el("tr");
      var identity = el("th", "cost-details-model", modelDisplayName(row.model));
      identity.setAttribute("scope", "row");
      identity.appendChild(el("span", "cost-details-caption", row.provider || "—"));
      tr.appendChild(identity);
      var tokens = el("td", "cost-details-number", fmtInteger(row.total));
      tokens.title = costDetailsTokens(row);
      tokens.setAttribute("aria-label", t("stats.totalTokens") + ": " + fmtInteger(row.total) + "; " + tokens.title);
      tr.appendChild(tokens);
      tr.appendChild(el("td", "cost-details-number", fmtInteger(row.calls)));
      var cost = normalizeStats({cost: row.cost, subscription_usage: (data.subscription_usage || []).filter(function (account) { return account.provider_type === row.provider_type; })}).cost;
      cost.currency = data.currency || cost.currency;
      var amount = el("td", "cost-details-number", costPrimary(cost));
      amount.title = costMeta(cost);
      tr.appendChild(amount); tbody.appendChild(tr);
    });
    table.appendChild(tbody); scroll.appendChild(table); body.appendChild(scroll);
  }
  var aggregate = data.legacy_unattributed;
  if (aggregate && statNumber(aggregate.total) > 0) {
    var historical = el("section", "cost-details-legacy");
    historical.appendChild(i18nEl("h3", "cost-details-legacy-title", "cost.legacyAggregate"));
    var historicalCost = normalizeStats({cost: aggregate.cost}).cost;
    historicalCost.currency = data.currency || historicalCost.currency;
    historical.appendChild(el("div", "cost-details-caption", t("stats.totalTokens") + ": " + fmtInteger(aggregate.total) + " · " + costPrimary(historicalCost)));
    historical.appendChild(i18nEl("p", "cost-details-caption", "cost.legacyAggregateNote"));
    body.appendChild(historical);
  }
  var legacy = 0, missing = 0, dates = [], usdDates = [], sources = [];
  rows.forEach(function (row) {
    legacy += statNumber(row.legacy_calls);
    missing += statNumber(row.missing_fx_calls);
    (Array.isArray(row.rate_dates) ? row.rate_dates : []).forEach(function (date) {
      if (typeof date === "string" && dates.indexOf(date) < 0) dates.push(date);
    });
    (Array.isArray(row.usd_rate_dates) ? row.usd_rate_dates : []).forEach(function (date) {
      if (typeof date === "string" && usdDates.indexOf(date) < 0) usdDates.push(date);
    });
    (Array.isArray(row.rate_sources) ? row.rate_sources : []).forEach(function (source) {
      if (typeof source === "string" && source && sources.indexOf(source) < 0) sources.push(source);
    });
  });
  if (legacy) body.appendChild(el("p", "cost-details-caption", tnv("cost.legacyNote", legacy, null, fmtInteger(legacy))));
  if (missing) {
    body.appendChild(el("p", "cost-details-caption", tnv("cost.missingFxNote", missing, null, fmtInteger(missing))));
    if (fetchRates) {
      var fetch = i18nEl("button", "btn cost-details-fetch-rates", "cost.fetchRates");
      fetch.type = "button";
      fetch.addEventListener("click", function () { fetchRates(fetch); });
      body.appendChild(fetch);
    }
  }
  if (dates.length) {
    var rates = el("details", "cost-details-rates");
    rates.appendChild(i18nEl("summary", "", "cost.ratesTitle"));
    dates.sort(); usdDates.sort(); sources.sort();
    var dateLabel = (sources.length && data.currency ? data.currency + " · " : "") + dates.join(", ");
    rates.appendChild(el("p", "cost-details-caption", t("cost.ratesNote")
      .replace("{source}", sources.length ? sources.join(", ") : data.rates_source || "—").replace("{dates}", dateLabel)));
    if (usdDates.length && (usdDates.length !== dates.length || usdDates.some(function (date, index) { return date !== dates[index]; })))
      rates.appendChild(el("p", "cost-details-caption cost-usd-rate-dates", t("cost.usdRatesNote").replace("{dates}", usdDates.join(", "))));
    body.appendChild(rates);
  }
  if (data.pending) body.appendChild(i18nEl("p", "cost-details-caption", "cost.pending"));
  return body;
}
function openCostDetails(sessionID) {
  if (activeAppDialog) activeAppDialog(null);
  var previousFocus = document.activeElement;
  var overlay = el("div", "app-dialog-overlay cost-details-overlay");
  var panel = el("div", "app-dialog cost-details-dialog");
  panel.setAttribute("role", "dialog");
  panel.setAttribute("aria-modal", "true");
  panel.setAttribute("aria-labelledby", "cost-details-title");
  var title = i18nEl("h2", "app-dialog-title", "cost.detailsTitle");
  title.id = "cost-details-title"; panel.appendChild(title);
  var scopeLabel = el("label", "cost-details-scope");
  scopeLabel.appendChild(i18nEl("span", "", "cost.scope"));
  var scope = el("select", "field-select");
  [["session", "cost.scope.session"], ["all", "cost.scope.all"]].forEach(function (choice) {
    var option = i18nEl("option", "", choice[1]);
    option.value = choice[0]; option.disabled = choice[0] === "session" && !sessionID;
    scope.appendChild(option);
  });
  scope.value = sessionID ? "session" : "all";
  scopeLabel.appendChild(scope); panel.appendChild(scopeLabel);
  var content = el("div"); content.setAttribute("aria-live", "polite"); panel.appendChild(content);
  var actions = el("div", "app-dialog-actions");
  var refresh = i18nEl("button", "btn", "common.refresh"); refresh.type = "button";
  var close = i18nEl("button", "btn", "common.close"); close.type = "button";
  actions.appendChild(refresh); actions.appendChild(close); panel.appendChild(actions);
  overlay.appendChild(panel); document.body.appendChild(overlay);
  var state = {closed: false, seq: 0, request: null, refresh: load};
  costDetailsState = state;
  function finish() {
    if (state.closed) return;
    state.closed = true; state.seq++;
    if (state.request) state.request.abort();
    document.removeEventListener("keydown", onKeyDown, true);
    overlay.remove();
    if (costDetailsState === state) costDetailsState = null;
    if (activeAppDialog === finish) activeAppDialog = null;
    var fallback = $("#stats-block .side-cost");
    if (previousFocus && previousFocus.isConnected) previousFocus.focus();
    else if (fallback) fallback.focus();
  }
  function onKeyDown(event) {
    if (event.key === "Escape") { event.preventDefault(); event.stopImmediatePropagation(); finish(); }
    else if (event.key === "Tab") {
      var controls = Array.from(panel.querySelectorAll("button:not([disabled]), select, summary, [tabindex='0']"));
      var first = controls[0], last = controls[controls.length - 1];
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
      else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
    }
  }
  function current(seq, requestScope) {
    if (state.closed || seq !== state.seq || requestScope !== scope.value) return false;
    if (requestScope === "session" && activeSessionID !== sessionID) { finish(); return false; }
    return true;
  }
  async function load() {
    if (state.closed) return;
    var seq = ++state.seq;
    if (state.request) state.request.abort();
    state.request = new AbortController();
    var requestScope = scope.value;
    var requestContext = costRatesContextKey();
    if (!current(seq, requestScope)) return;
    if (content.contains(document.activeElement) || document.activeElement === refresh) scope.focus();
    // A refresh of shown details keeps them until the new data arrives.
    var shown = content.querySelector(".cost-details-body");
    if (!shown) content.replaceChildren(i18nEl("div", "usage-loading", "common.loading"));
    content.setAttribute("aria-busy", "true");
    refresh.disabled = true;
    try {
      var url = "/api/costs" + (requestScope === "session" ? "?session=" + encodeURIComponent(sessionID) : "");
      var data = await j(url, {signal: state.request.signal});
      if (!current(seq, requestScope)) return;
      var body = renderCostDetails(data, fetchRates);
      // Keep the shown subscription bars: patch them instead of re-creating.
      var oldSummary = shown && shown.isConnected ? shown.querySelector(".subscription-summary") : null;
      var newSummary = body.querySelector(".subscription-summary");
      if (oldSummary && newSummary && typeof patchDomInPlace === "function") newSummary.replaceWith(patchDomInPlace(oldSummary, newSummary));
      content.replaceChildren(body);
      observeCostRatesPending(Object.prototype.hasOwnProperty.call(data, "pending") ? !!data.pending : null,
        data.rates_generation, "popup", function () {
        return current(seq, requestScope) && requestContext === costRatesContextKey();
      });
    } catch (error) {
      if (current(seq, requestScope)) content.replaceChildren(errorEl("div", "usage-empty", error, t("common.error")));
    } finally {
      if (!state.closed && seq === state.seq) { content.setAttribute("aria-busy", "false"); refresh.disabled = false; }
    }
  }
  async function fetchRates(button) {
    if (state.closed || button.disabled) return;
    var seq = ++state.seq, requestScope = scope.value;
    if (!current(seq, requestScope)) return;
    if (state.request) state.request.abort();
    state.request = new AbortController();
    if (document.activeElement === button) scope.focus();
    button.disabled = true;
    button.setAttribute("aria-busy", "true");
    try {
      await j("/api/costs/rates", {method: "POST", headers: {"Content-Type": "application/json"},
        body: JSON.stringify({session_id: requestScope === "session" ? sessionID : ""}), signal: state.request.signal});
      if (!current(seq, requestScope)) return;
      await load();
      renderStats();
    } catch (error) {
      if (current(seq, requestScope)) {
        button.disabled = false;
        button.setAttribute("aria-busy", "false");
        var previousError = content.querySelector(".cost-details-error");
        if (previousError) previousError.remove();
        content.appendChild(errorEl("p", "cost-details-caption cost-details-error", error, t("common.error")));
      }
    }
  }
  activeAppDialog = finish;
  document.addEventListener("keydown", onKeyDown, true);
  close.addEventListener("click", finish);
  overlay.addEventListener("mousedown", function (event) { if (event.target === overlay) finish(); });
  scope.addEventListener("change", load); refresh.addEventListener("click", load);
  close.focus();
  return load();
}

var statsRenderSeq = 0;
// The newest render whose data reached the panel. A refresh superseded by a
// newer request still applies its data when nothing newer was applied yet:
// with renders started every second during a turn and /api/stats slower than
// that (a huge conversation, a loaded CPU), every render used to be dropped
// and the panel stayed on its skeleton.
var statsAppliedSeq = 0;
// One active conversation only. A model switch does not change the session
// average, and an unavailable refresh cannot erase its last good measurement.
var statsGenerationState = {session: null, persisted: null, live: null};
function statsGenerationForSession(session) {
  if (statsGenerationState.session !== session) {
    statsGenerationState = {session: session, persisted: null, live: null};
  }
  return statsGenerationState;
}
function rememberStatsLiveSpeed(turn, session) {
  var state = statsGenerationForSession(session);
  if (!session || !turn || turn.sessionID !== session || !turn.ev) return;
  var rate = turn.ev.generation_tps;
  if (typeof rate === "number" && Number.isFinite(rate) && rate > 0) {
    state.live = {rate: rate, model: String(turn.ev.model || "")};
  }
}
function statsLiveTurnForSession(session) {
  return lastTurn && (!lastTurn.sessionID || lastTurn.sessionID === session) ? lastTurn : null;
}
function appendSessionGenerationSpeed(parent, speed, live, turn) {
  var known = speed && typeof speed.rate === "number" && Number.isFinite(speed.rate) && speed.rate > 0;
  var row = statRow(t("generation.session_speed"), known ? fmtDecimal1(speed.rate) + " tok/s" : "—");
  row.classList.add("generation-speed", "stats-session-generation-speed");
  row.title = t("generation.session_speed_hint");
  row.dataset.i18nTitle = "generation.session_speed_hint";
  parent.appendChild(row);
  // This is a last measured response, not a reconstructed session average.
  // Keep it separate from the persisted turn's model and token counts.
  if (!known && live && !generationSpeedText(turn && turn.ev)) {
    var fallback = statRow(t("generation.last_measured_speed"), fmtDecimal1(live.rate) + " tok/s");
    fallback.classList.add("generation-speed", "stats-live-generation-speed");
    fallback.title = t("generation.speed_hint") + " · " + modelDisplayName(live.model);
    parent.appendChild(fallback);
  }
}
function appendLastTurnStats(parent, turn) {
  if (!turn || !turn.ev) return;
  parent.appendChild(i18nEl("div", "stats-head", turn.kind === "model_call" ? "usage.lastModelCall" : "stats.turn"));
  var ev = turn.ev;
  // An unknown model of a saved turn stays unknown ("—"); "no model" reads in the UI language.
  parent.appendChild(statRow(t("stats.model"), ev.model ? modelDisplayName(ev.model) : "—"));
  var evalTok = (ev.tok_in || 0) - (ev.tok_cached || 0);
  if (ev.tok_cached) parent.appendChild(statRow("cache / eval / gen", fmtCompactNumber(ev.tok_cached) + " / " + fmtCompactNumber(evalTok) + " / " + fmtCompactNumber(ev.tok_out)));
  else if (ev.tok_total) parent.appendChild(statRow("in / gen", fmtCompactNumber(ev.tok_in) + " / " + fmtCompactNumber(ev.tok_out)));
  if (ev.cache_hit_pct) parent.appendChild(statRow(t("run.cached"), ev.cache_hit_pct + "%"));
  if (ev.reasoning_tok) parent.appendChild(statRow(t("run.think"), fmtCompactNumber(ev.reasoning_tok)));
  var speed = generationSpeedText(ev);
  if (speed) {
    var speedRow = statRow(t("generation.speed"), speed);
    speedRow.classList.add("generation-speed", "stats-last-turn-generation-speed"); speedRow.title = t("generation.speed_hint");
    speedRow.dataset.i18nTitle = "generation.speed_hint"; parent.appendChild(speedRow);
  }
  if (turn.tools) parent.appendChild(statRow(t("run.tools"), String(turn.tools)));
}
function statsSelectionCurrent(seq, session, model, provider) {
  return !ui.sidebarHidden && seq === statsRenderSeq && session === activeSessionID && model === activeModelID &&
    provider === (typeof activeProviderID === "string" ? activeProviderID : "");
}
function statsConfigScope() {
  return JSON.stringify([activeSessionID, activeModelID, typeof activeProviderID === "string" ? activeProviderID : "",
    typeof projectEpoch === "number" ? projectEpoch : 0, ui.lang]);
}
function statsProjectTransition() {
  return typeof projectTransitionSeq === "number" ? projectTransitionSeq : 0;
}
function statsConfigGroup(target, scope, current) {
  var group = target.querySelector(".stats-config");
  if (!group || group.statsConfigState.scope !== scope) {
    if (group) group.remove();
    group = el("div", "stats-config");
    group.statsConfigState = {scope: scope, revision: 0, pending: {}, count: 0, tail: null, snapshot: null, reconcile: false};
    target.appendChild(group);
  }
  // Same-selection stats refreshes retain the confirmed controls and any saves.
  // The state belongs to this DOM group, not a global configuration cache.
  group.statsConfigState.current = function () {
    return current() && target.isConnected && $("#stats-block") === target && group.parentNode === target;
  };
  return group;
}
function statsConfigCanSave(control, key) {
  var group = control.closest(".stats-config"), state = group && group.statsConfigState;
  return !!(state && control.isConnected && state.current() && !state.pending[key]);
}
function refreshStatsConfig(group) {
  var state = group.statsConfigState;
  if (!state.reconcile || state.count || !state.current()) return;
  var revision = state.revision;
  // Keep the requirement until a current read or later authoritative save wins.
  // A failed newer save must not lose a reconciliation it invalidated.
  // This exceptional read is separate from saving: failure must not roll back
  // a confirmed mutation, and a newer save invalidates the read's result.
  j("/api/config").then(function (cfg) {
    if (state.current() && !state.count && revision === state.revision) {
      state.reconcile = false;
      renderStatsConfig(group, cfg);
    }
  }).catch(function (error) {
    if (state.current() && revision === state.revision) {
      state.reconcile = false;
      toastError(error);
    }
  });
}
function reconcileStatsConfig(project) {
  if (project !== (typeof projectEpoch === "number" ? projectEpoch : 0)) return;
  var target = $("#stats-block"), group = target && target.querySelector(".stats-config");
  var state = group && group.statsConfigState;
  if (!state || !state.current()) return;
  // A successful save outlived its controls. Do not reuse its full snapshot:
  // current controls may have newer saves, so read only after those settle.
  state.revision++;
  state.reconcile = true;
  refreshStatsConfig(group);
}
function saveStatsConfig(control, key, value) {
  if (!statsConfigCanSave(control, key)) return Promise.resolve(false);
  var group = control.closest(".stats-config"), state = group.statsConfigState;
  var requestProject = typeof projectEpoch === "number" ? projectEpoch : 0;
  var requestTransition = statsProjectTransition();
  state.revision++;
  state.pending[key] = true;
  state.count++;
  async function post() {
    // Cancel unsent old-UI actions at project initiation, not its delayed ack.
    if (!state.current() || requestTransition !== statsProjectTransition()) return false;
    var cfg, revision = state.revision;
    try {
      cfg = await jpost("/api/config", {key: key, value: value});
    } catch (error) {
      if (state.current()) throw error;
      return false;
    }
    if (!state.current()) {
      reconcileStatsConfig(requestProject);
      return false;
    }
    state.snapshot = cfg;
    // This response includes mutations confirmed before this request began,
    // but not a reconciliation requested while the save was in flight.
    if (revision === state.revision) state.reconcile = false;
    return true;
  }
  // Full POST snapshots have no server revision. Serialize this group's saves
  // rather than guessing which overlapping snapshot contains the other knob.
  var task = (state.tail ? state.tail.then(post) : post()).finally(function () {
    delete state.pending[key];
    state.count--;
    if (!state.count) {
      var cfg = state.snapshot;
      state.snapshot = null;
      state.tail = null;
      if (state.current()) {
        if (cfg && !state.reconcile) renderStatsConfig(group, cfg);
        refreshStatsConfig(group);
      }
    }
  });
  state.tail = task.catch(function () {});
  return task;
}
// Last shown subscription view per conversation (flicker fix): a refresh that
// lacks an account or a window (a source not answered yet), or carries an
// older snapshot, keeps what was shown; accounts and windows keep their order
// and the block never gets shorter while the conversation stays open.
var statsSubscriptionMemo = {session: null, accounts: Object.create(null), order: [], types: [], height: 0};
function statsSubscriptionMemoFor(session) {
  var memo = statsSubscriptionMemo;
  if (memo.session !== session) {
    memo.session = session; memo.accounts = Object.create(null); memo.order = []; memo.types = []; memo.height = 0;
  }
  return memo;
}
function subscriptionWindowRank(w) {
  var rank = {five_hour: 0, primary: 1, seven_day: 2, secondary: 3}[w && w.id];
  return rank == null ? 4 : rank;
}
function stableSubscriptionAccounts(session, accounts) {
  var memo = statsSubscriptionMemoFor(session);
  (accounts || []).forEach(function (a) {
    var key = (a.provider_type || a.provider || "") + "|" + (a.account || "");
    var prev = memo.accounts[key];
    // An older snapshot never replaces a newer one (bars never go back).
    if (prev && prev.captured_at && a.captured_at && Date.parse(a.captured_at) < Date.parse(prev.captured_at)) return;
    var merged = Object.assign({}, a), seen = Object.create(null);
    merged.windows = (a.windows || []).slice();
    merged.windows.forEach(function (w) { seen[w.id] = true; });
    if (prev) {
      (prev.windows || []).forEach(function (w) {
        var expired = typeof subscriptionWindowExpired === "function" && subscriptionWindowExpired(w);
        if (!seen[w.id] && !expired) merged.windows.push(w);
      });
      if (merged.reset_credits == null && prev.reset_credits != null) merged.reset_credits = prev.reset_credits;
    }
    merged.windows.sort(function (x, y) { return subscriptionWindowRank(x) - subscriptionWindowRank(y); });
    if (!prev) memo.order.push(key);
    memo.accounts[key] = merged;
  });
  return memo.order.map(function (key) { return memo.accounts[key]; });
}
function stableProviderTypes(session, types) {
  var memo = statsSubscriptionMemoFor(session);
  (types || []).forEach(function (type) { if (type && memo.types.indexOf(type) < 0) memo.types.push(type); });
  return memo.types.slice();
}

// Last statistics per conversation (startup flicker fix): opening a
// conversation renders its cached snapshot at once, in the same frame, and
// the fresh one is patched in place. Without a cache the panel keeps the
// last known height (a stable skeleton) until the data arrives.
var STATS_CACHE_KEY = "supercli.statsCache.v1", STATS_CACHE_MAX = 20;
function statsCacheRead() {
  try {
    var raw = typeof localStorage === "object" && localStorage ? localStorage.getItem(STATS_CACHE_KEY) : null;
    var data = raw ? JSON.parse(raw) : null;
    return data && typeof data === "object" && data.sessions ? data : {sessions: {}, order: [], height: 0};
  } catch (e) { return {sessions: {}, order: [], height: 0}; }
}
// Read once at load; kept in memory and written back when the page is
// hidden or closed (no storage write per refresh).
var statsCacheMem = null;
function statsCacheData() {
  if (!statsCacheMem) statsCacheMem = statsCacheRead();
  return statsCacheMem;
}
function statsCacheWrite(data) {
  try { if (typeof localStorage === "object" && localStorage) localStorage.setItem(STATS_CACHE_KEY, JSON.stringify(data)); } catch (e) {}
}
function statsCacheFlush() { if (statsCacheMem) statsCacheWrite(statsCacheMem); }
if (typeof window === "object" && window && typeof window.addEventListener === "function") {
  window.addEventListener("pagehide", statsCacheFlush);
  if (typeof document === "object" && document && typeof document.addEventListener === "function")
    document.addEventListener("visibilitychange", function () { if (document.hidden) statsCacheFlush(); });
}
function statsCacheGet(session) {
  var data = statsCacheData();
  return Object.prototype.hasOwnProperty.call(data.sessions, session || "") ? data.sessions[session || ""] : null;
}
function statsCachePut(session, raw, height) {
  var data = statsCacheData(), key = session || "";
  data.sessions[key] = raw;
  data.order = (data.order || []).filter(function (k) { return k !== key; });
  data.order.push(key);
  while (data.order.length > STATS_CACHE_MAX) delete data.sessions[data.order.shift()];
  if (height > 0) data.height = height;
}

async function renderStats() {
  var targetBox = $("#stats-block");
  if (!targetBox || ui.sidebarHidden) return;
  // Another conversation with a cached snapshot: render it first (no blank
  // phase), then refresh in place.
  if (targetBox.dataset.statsSession !== activeSessionID) {
    var cached = statsCacheGet(activeSessionID);
    // Synchronous up to its first render (the cached data needs no fetch);
    // the fresh pass below supersedes it.
    if (cached) renderStatsFrom(cached);
  }
  return renderStatsFrom(null);
}

// A language switch redraws the shown statistics at once from the data they
// were built from (labels and number format); the fetch after it only
// refreshes the values. Without this the old language stayed until /api/stats
// answered, seconds on a loaded machine.
function renderStatsForLocale() {
  var targetBox = $("#stats-block");
  if (!targetBox || ui.sidebarHidden) return Promise.resolve();
  if (targetBox.dataset.statsSession === activeSessionID) {
    var shown = statsLastRaw[activeSessionID] || statsCacheGet(activeSessionID);
    if (shown) renderStatsFrom(shown);
  }
  return renderStats();
}

async function renderStatsFrom(cachedRaw) {
  var targetBox = $("#stats-block");
  if (!targetBox || ui.sidebarHidden) return;
  var seq = ++statsRenderSeq;
  var requestSession = activeSessionID;
  var requestModel = activeModelID;
  var requestProvider = typeof activeProviderID === "string" ? activeProviderID : "";
  var requestScope = statsConfigScope();
  function sameView() {
    return !ui.sidebarHidden && requestSession === activeSessionID && requestModel === activeModelID &&
      requestProvider === (typeof activeProviderID === "string" ? activeProviderID : "") && requestScope === statsConfigScope() &&
      targetBox.isConnected;
  }
  function current() {
    return statsSelectionCurrent(seq, requestSession, requestModel, requestProvider) && requestScope === statsConfigScope();
  }
  var speedState = statsGenerationForSession(requestSession);
  rememberStatsLiveSpeed(lastTurn, requestSession);
  // Retain the same session's meter while the requested snapshot is loading.
  // A different conversation must never inherit that meter, even briefly.
  if (targetBox.dataset.statsSession !== requestSession) {
    // A stable skeleton at the last known height while the data loads.
    var lastHeight = Math.ceil(targetBox.getBoundingClientRect ? targetBox.getBoundingClientRect().height : 0) || statsCacheData().height || 0;
    targetBox.innerHTML = "";
    if (lastHeight > 0 && targetBox.style) targetBox.style.minHeight = lastHeight + "px";
    appendSessionGenerationSpeed(targetBox, null, null, null);
    appendCompactContext(targetBox, null);
  }
  targetBox.dataset.statsSession = requestSession;
  var selection = JSON.stringify([requestModel, requestProvider]);
  // (Not on the first render: there is no previous selection to replace.)
  if (targetBox.dataset.statsSelection && targetBox.dataset.statsSelection !== selection) {
    // The newly selected model is named at once; its limit follows with
    // the data (no "—" placeholder in the meantime).
    var oldActive = targetBox.querySelector(".stats-active-context");
    if (oldActive) oldActive.remove();
    appendActiveContext(targetBox, {model: requestModel, provider: requestProvider, window: 0, windowSource: ""}, null, null);
  }
  targetBox.dataset.statsSelection = selection;
  targetBox.setAttribute("role", "region");
  targetBox.setAttribute("aria-label", t("side.stats"));
  targetBox.setAttribute("aria-live", "polite");
  targetBox.setAttribute("aria-busy", "true");
  var box = el("div");
  var costSnapshot = null, freshRaw = null;

  var configBox = statsConfigGroup(targetBox, requestScope, current);
  var configState = configBox.statsConfigState;
  var configRevision = configState.revision, configPending = configState.count > 0;
  var cfgPromise = j("/api/config").then(function (cfg) {
    if (current() && configState.current() && !configPending && !configState.count && configRevision === configState.revision)
      renderStatsConfig(configBox, cfg);
  }).catch(function () {});
  try {
    var raw = cachedRaw || await j(statsURL());
    // Merged into the last values of this conversation (this page, else the
    // cache): an incomplete response never clears a field.
    var prevRaw = statsLastRaw[requestSession] || statsCacheGet(requestSession);
    if (raw && prevRaw && prevRaw !== raw) raw = mergeStatsRaw(prevRaw, raw);
    if (raw) statsLastRaw[requestSession] = raw;
    // Valid for its conversation even when a newer render superseded it.
    if (!cachedRaw && raw) statsCachePut(requestSession, raw, 0);
    if (!current()) {
      // Superseded: apply anyway when it is still this view and no newer
      // render has applied its data.
      if (!sameView() || seq <= statsAppliedSeq) return;
    }
    statsAppliedSeq = seq;
    if (!cachedRaw) freshRaw = raw;
    var stats = normalizeStats(raw);
    var turn = stats.lastTurn || statsLiveTurnForSession(requestSession);
    appendLastTurnStats(box, turn);
    box.appendChild(i18nEl("div", "stats-head", "stats.sessionSection"));
    if (stats.session.provider) box.appendChild(statRow(t("stats.provider"), stats.session.provider));
    box.appendChild(statRow(t("stats.model"), modelDisplayName(selectedModelID(stats.session.model) || stats.model)));
    if (stats.generationSpeed.rate !== null) speedState.persisted = stats.generationSpeed;
    appendSessionGenerationSpeed(box, stats.generationSpeed, speedState.live, turn);
    appendSidebarUsage(box, stats.tokens);
    if (stats.dailyTokens > 0) box.appendChild(statRow(t("stats.daily"), fmtCompactNumber(stats.dailyTokens)));
    appendCompactContext(box, stats.context);
    appendActiveContext(box, stats.activeContext, stats.context, stats.session);
    stats.cost.subscriptionUsage = stableSubscriptionAccounts(requestSession, stats.cost.subscriptionUsage);
    appendSidebarCost(box, stats.cost, stableProviderTypes(requestSession,
      [stats.session.providerType, stats.activeContext ? stats.activeContext.providerType : ""].concat(stats.providerTypesUsed || [])));
    if (typeof noteResetCreditsStats === "function") noteResetCreditsStats(stats.cost.subscriptionUsage, stats.autoReset);
    appendUsageLimits(box, stats.usageLimits);
    costSnapshot = stats.cost;
    // Missing/old quota snapshot: refresh in the background (throttled), never
    // blocking this render; a successful refresh re-renders statistics.
    if (typeof subscriptionUsageNeedsRefresh === "function" && subscriptionUsageNeedsRefresh(stats.cost.subscriptionUsage))
      requestSubscriptionUsageRefresh(false);
  } catch (e) {
    if (!current()) return;
    // A failed refresh keeps the panel already shown for this conversation
    // (it used to collapse to an error line until the next refresh).
    var shownReal = targetBox.dataset.statsSession === requestSession && typeof targetBox.querySelectorAll === "function" &&
      Array.from(targetBox.querySelectorAll(".stat-row .v")).some(function (v) { return !statsPlaceholderText(v.textContent); });
    if (targetBox.querySelector && (targetBox.querySelector('[data-patch-key="side-cost"]') || shownReal)) {
      await cfgPromise;
      if (current()) targetBox.setAttribute("aria-busy", "false");
      return;
    }
    var liveTurn = statsLiveTurnForSession(requestSession);
    appendLastTurnStats(box, liveTurn);
    appendSessionGenerationSpeed(box, speedState.persisted, speedState.live, liveTurn);
    box.appendChild(errorEl("div", "side-empty", e, t("common.error")));
    appendCompactContext(box, null);
  }

  // Delegations stay visible when present, but an empty section would make the
  // narrow inspector feel like a dashboard rather than a compact HUD.
  if (workersSeen.length) {
    box.appendChild(i18nEl("div", "stats-head", "stats.workers"));
    workersSeen.slice(-8).forEach(function (wk) {
      box.appendChild(statRow(wk.name + (wk.status ? " · " + wk.status : ""), clip(wk.summary, 40) || "—"));
    });
  }

  // Leave the independently usable config group connected (including focus).
  // Session/worker rows always precede it, whichever request finished first.
  // The subscription/cost block is patched in place, so periodic refreshes
  // only change its text and bar widths instead of rebuilding it.
  keepShownStatValues(targetBox, box);
  if (typeof reconcileChildren === "function") {
    var oldCost = Array.from(targetBox.children).find(function (node) { return node.getAttribute("data-patch-key") === "side-cost"; });
    var newCost = Array.from(box.children).find(function (node) { return node.getAttribute("data-patch-key") === "side-cost"; });
    var costOpen = newCost && newCost.costOpen;
    reconcileChildren(targetBox, Array.from(box.childNodes).concat([configBox]));
    if (oldCost && oldCost.isConnected && costOpen) oldCost.costOpen = costOpen;
    // The usage block never gets shorter during refreshes of one conversation.
    var shownCost = Array.from(targetBox.children).find(function (node) { return node.getAttribute("data-patch-key") === "side-cost"; });
    if (shownCost && typeof shownCost.getBoundingClientRect === "function") {
      var memo = statsSubscriptionMemoFor(requestSession);
      shownCost.style.minHeight = "";
      memo.height = Math.max(memo.height, Math.ceil(shownCost.getBoundingClientRect().height));
      if (memo.height) shownCost.style.minHeight = memo.height + "px";
    }
  } else {
    Array.from(targetBox.childNodes).forEach(function (node) { if (node !== configBox) node.remove(); });
    Array.from(box.childNodes).forEach(function (node) { targetBox.insertBefore(node, configBox); });
  }
  if (costSnapshot && targetBox.style) targetBox.style.minHeight = "";
  if (freshRaw) statsCachePut(requestSession, freshRaw, Math.ceil(targetBox.getBoundingClientRect ? targetBox.getBoundingClientRect().height : 0));
  if (costSnapshot) observeCostRatesPending(costSnapshot.ratesPendingKnown ? costSnapshot.ratesPending : null,
    costSnapshot.ratesGeneration, "hud", function () {
    return current() && targetBox.isConnected;
  });
  await cfgPromise;
  if (current()) targetBox.setAttribute("aria-busy", "false");
}

function renderStatsConfig(box, cfg) {
  box.replaceChildren();
  // Orchestrator switch — visible without digging (config.toml knob).
  if (cfg) {
    var knob = null;
    (cfg.knobs || []).forEach(function (k) { if (k.key === "orchestrator") knob = k; });
    if (knob) {
      box.appendChild(i18nEl("div", "stats-head", "stats.orch"));
      var row = el("div", "stat-row");
      row.title = t("stats.orchTooltip");
      row.appendChild(i18nEl("span", "", "stats.orchDesc"));
      supercliStatsToggle(row, "orchestrator", knob.state || "default", ["default", "on", "off"].map(function (st) {
        return { state: st, value: st, label: st === "default" ? t("stats.orchAuto") : (st === "on" ? t("stats.orchOn") : t("stats.orchOff")) };
      }));
      box.appendChild(row);
      // Delegated workers: model and request-scoped thinking preference.
      var knobM = null;
      (cfg.knobs || []).forEach(function (k) { if (k.key === "task_model") knobM = k; });
      if (knobM) {
        var rowM = el("div", "stat-row");
        rowM.title = t("stats.taskModelTooltip");
        rowM.appendChild(i18nEl("span", "", "stats.taskModel"));
        supercliOrchPicker(rowM, knobM, function (v) {
          saveStatsConfig(rowM, "task_model", v)
            .catch(function (e2) { toast(e2.message); });
        });
        box.appendChild(rowM);
      }
      appendTaskEffortRow(box, cfg);
    }
    appendModesSection(box, cfg);
  }
  // Wrapping the group must not trigger .stats-head:first-child's zero margin
  // where this header previously followed the session/worker rows.
  if (box.firstChild) box.firstChild.style.marginTop = "16px";
}

// A click must not wait for config I/O to show its selected state.
// Dependent fields still wait for the confirmed full POST snapshot.
// Keep one save in flight per switch; a failed save restores the previous pick.
function supercliStatsToggle(container, key, current, choices) {
  var seg = el("span", "seg"), pending = false;
  var buttons = [];
  function paint() {
    seg.setAttribute("aria-busy", pending ? "true" : "false");
    buttons.forEach(function (item) {
      var selected = item.state === current;
      item.button.classList.toggle("on", selected);
      item.button.setAttribute("aria-pressed", selected ? "true" : "false");
      item.button.disabled = pending;
    });
  }
  choices.forEach(function (choice) {
    var button = el("button", "", choice.label);
    button.type = "button";
    button.addEventListener("click", function () {
      if (pending || choice.state === current || !seg.contains(button) || !statsConfigCanSave(seg, key)) return;
      var previous = current;
      current = choice.state;
      pending = true;
      paint();
      saveStatsConfig(seg, key, choice.value)
        .then(function (saved) {
          if (saved === false) current = previous;
        }, function (error) {
          current = previous;
          throw error;
        })
        .catch(function (error) { toastError(error); })
        .finally(function () { pending = false; paint(); });
    });
    buttons.push({ state: choice.state, button: button });
    seg.appendChild(button);
  });
  paint();
  container.appendChild(seg);
}

// appendModesSection renders the "Modes" group: the few switches the user,
// not the model, decides — which model gives second opinions (or none) and
// whether the model may start Darwin by itself.
function appendModesSection(box, cfg) {
  var knobs = {};
  (cfg.knobs || []).forEach(function (k) { knobs[k.key] = k; });
  var knobA = knobs.advisor_model, knobR = knobs.review_model, knobD = knobs.darwin;
  if (!knobA && !knobR && !knobD) return;
  box.appendChild(i18nEl("div", "stats-head", "stats.modes"));
  // Advisor model — where task advise:true second opinions go.
  // Empty = the worker model; "off" hides the second opinion entirely.
  if (knobA) {
    var rowA = el("div", "stat-row mode-row");
    rowA.appendChild(i18nEl("span", "", "stats.advModel"));
    supercliOrchPicker(rowA, knobA, function (v) {
      saveStatsConfig(rowA, "advisor_model", v)
        .catch(function (e2) { toast(e2.message); });
    }, "stats.advModelDef");
    box.appendChild(rowA);
    if ((knobA.raw || "").trim().toLowerCase() !== "off")
      appendEffortRow(box, knobs.advisor_reasoning_effort, "effort.advisor", "effort.hint.advisor", knobs.advisor_fast_mode);
  }
  // Sprawdzanie (review_model) — after the work is done the chosen model
  // checks the changes and sends notes back to the main model. The picker's
  // default entry (empty value) means off: no review, zero cost.
  if (knobR) {
    var rowR = el("div", "stat-row mode-row");
    rowR.appendChild(i18nEl("span", "", "stats.reviewModel"));
    rowR.title = t("stats.reviewModelTip");
    supercliOrchPicker(rowR, knobR, function (v) {
      saveStatsConfig(rowR, "review_model", v)
        .catch(function (e2) { toast(e2.message); });
    }, "stats.reviewModelOff");
    box.appendChild(rowR);
    if ((knobR.raw || "").trim() && (knobR.raw || "").trim().toLowerCase() !== "off")
      appendEffortRow(box, knobs.review_reasoning_effort, "effort.review", "effort.hint.review", knobs.review_fast_mode);
  }
  // Darwin — off by default (N candidates = N× cost); on offers the tool.
  if (knobD) {
    var rowD = el("div", "stat-row mode-row");
    rowD.appendChild(i18nEl("span", "", "stats.darwinTool"));
    rowD.title = t("setting.darwin.desc");
    var cur = knobD.state === "on" ? "on" : "off";
    supercliStatsToggle(rowD, "darwin", cur, ["on", "off"].map(function (st) {
      return { state: st, value: st === "on" ? "on" : "default", label: t("set.state." + st) };
    }));
    box.appendChild(rowD);
    if (cur === "on") {
      appendDarwinModelRow(box, knobs.darwin_models);
      appendDarwinPoolRow(box, knobs.darwin_pool_size);
      appendEffortRow(box, knobs.darwin_reasoning_effort, "effort.darwin", "effort.hint.darwin", knobs.darwin_fast_mode);
    }
  }
}

// Darwin candidate model (darwin_models). The picker saves one entry; a
// hand-written multi-model list ("a ; b") is shown as-is and kept until
// the user picks something else. Empty = the main model.
function appendDarwinModelRow(box, knob) {
  if (!knob) return;
  var row = el("div", "stat-row mode-row");
  row.appendChild(i18nEl("span", "", "stats.darwinModel"));
  supercliOrchPicker(row, knob, function (v) {
    saveStatsConfig(row, "darwin_models", v)
      .catch(function (e2) { toast(e2.message); });
  }, "stats.darwinModelDef");
  box.appendChild(row);
}

// Darwin candidate count (darwin_pool_size): auto (model decides) or 1-10.
function appendDarwinPoolRow(box, knob) {
  if (!knob) return;
  var row = el("div", "stat-row mode-row");
  row.title = t("stats.darwinPoolTip");
  row.appendChild(i18nEl("span", "", "stats.darwinPool"));
  supercliEffortPicker(row, knob, function (value) {
    return saveStatsConfig(row, knob.key, value);
  }, ["", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10"], "stats.darwinPoolAuto");
  box.appendChild(row);
}

function appendTaskEffortRow(box, cfg) {
  var find = function (key) { return (cfg.knobs || []).find(function (k) { return k.key === key; }); };
  appendEffortRow(box, find("task_reasoning_effort"), "stats.taskEffort", "stats.taskEffortTooltip", find("task_fast_mode"));
}

// A role's thinking picker; fastKnob (<role>_fast_mode) adds the "Tryb
// szybki" section under the levels, as in the main model's reasoning menu.
function appendEffortRow(box, knob, labelKey, tipKey, fastKnob) {
  if (!knob) return;
  var row = el("div", "stat-row mode-row");
  row.title = t(tipKey);
  row.appendChild(i18nEl("span", "", labelKey));
  supercliEffortPicker(row, knob, function (value) {
    return saveStatsConfig(row, knob.key, value);
  }, null, null, fastKnob && {
    state: fastKnob.state === "on" || fastKnob.state === "off" ? fastKnob.state : "default",
    save: function (state) { return saveStatsConfig(row, fastKnob.key, state); },
  });
  box.appendChild(row);
}

// Short, searchable-model-picker styled list. Save failures leave the old value.
// values/emptyKey optionally replace the effort levels and the label of "".
// A stored enum value in the UI language (reasoning levels as in the main
// model selector, on/off as states). The stored value never changes; model
// ids and numbers are shown as they are.
// The short value for a one-line picker button: "bardzo wysokie" for
// "bardzo wysokie (xhigh)"; the full label goes into the tooltip.
function shortKnobValueLabel(raw) {
  return String(knobValueLabel(raw)).replace(/\s*\([^()]*\)\s*$/, "");
}
function setPickerLabel(btn, text, full) {
  btn.textContent = text;
  btn.title = full || text;
}
function knobValueLabel(raw) {
  var value = String(raw == null ? "" : raw).trim();
  if (!value) return value;
  var lower = value.toLowerCase();
  if (lower === "off" || lower === "on") return t("set.value." + lower);
  var key = "model.level." + lower;
  var label = t(key);
  return label === key ? value : label;
}

// fast, when given ({state: "default"|"on"|"off", save(state)}), adds the
// role's Codex fast mode as a "Tryb szybki" section under the levels, like
// the main model's reasoning menu; the button shows ⚡ while it is forced on.
function supercliEffortPicker(container, knob, onSave, values, emptyKey, fast) {
  values = values || ["", "none", "minimal", "low", "medium", "high", "xhigh", "max"];
  emptyKey = emptyKey || "stats.effortInherit";
  var current = knob.raw || "";
  var wrap = el("span", "orch-pick effort-pick");
  var btn = el("button", "orch-btn", "");
  function fastMark() { return fast && fast.state === "on" ? " ⚡" : ""; }
  function paintButton() {
    setPickerLabel(btn, (current ? shortKnobValueLabel(current) : t(emptyKey)) + fastMark(), current ? knobValueLabel(current) : t(emptyKey));
  }
  paintButton();
  btn.type = "button";
  btn.setAttribute("aria-label", container.firstChild ? container.firstChild.textContent : t(emptyKey));
  btn.setAttribute("aria-haspopup", "listbox");
  btn.setAttribute("aria-expanded", "false");
  var pop = el("div", "orch-pop");
  pop.hidden = true;
  pop.setAttribute("role", "listbox");
  function close() { pop.hidden = true; btn.setAttribute("aria-expanded", "false"); }
  values.forEach(function (effort) {
    var row = el("button", "prow effort-opt" + (effort === current ? " active" : ""));
    row.type = "button";
    row.setAttribute("role", "option");
    row.setAttribute("aria-selected", effort === current ? "true" : "false");
    row.appendChild(el("span", "state-dot"));
    row.appendChild(el("span", "pname", effort ? knobValueLabel(effort) : t(emptyKey)));
    row.addEventListener("click", function () {
      if (!row.isConnected || !container.contains(row)) return;
      close(); btn.focus();
      if (effort === current || btn.disabled) return;
      btn.disabled = true;
      Promise.resolve().then(function () { return onSave(effort); })
        .then(function (saved) {
          if (saved === false) return;
          current = effort;
          paintButton();
          Array.from(pop.querySelectorAll(".effort-opt")).forEach(function (item) {
            var active = item === row;
            item.classList.toggle("active", active);
            item.setAttribute("aria-selected", active ? "true" : "false");
          });
        })
        .catch(function (err) { toastError(err); })
        .finally(function () { btn.disabled = false; });
    });
    pop.appendChild(row);
  });
  if (fast) {
    pop.appendChild(i18nEl("div", "ptitle fast-title", "model.fastMode"));
    ["default", "on", "off"].forEach(function (state) {
      var row = el("button", "prow fast-opt" + (state === fast.state ? " active" : ""));
      row.type = "button";
      row.dataset.fast = state;
      row.setAttribute("role", "option");
      row.setAttribute("aria-selected", state === fast.state ? "true" : "false");
      row.appendChild(el("span", "state-dot"));
      row.appendChild(el("span", "pname", t(state === "default" ? "setting.task_fast_mode.inherit" : "set.value." + state)));
      row.addEventListener("click", function () {
        if (!row.isConnected || !container.contains(row)) return;
        close(); btn.focus();
        if (state === fast.state || btn.disabled) return;
        btn.disabled = true;
        Promise.resolve().then(function () { return fast.save(state); })
          .then(function (saved) {
            if (saved === false) return;
            fast.state = state;
            paintButton();
            Array.from(pop.querySelectorAll(".fast-opt")).forEach(function (item) {
              var active = item === row;
              item.classList.toggle("active", active);
              item.setAttribute("aria-selected", active ? "true" : "false");
            });
          })
          .catch(function (err) { toastError(err); })
          .finally(function () { btn.disabled = false; });
      });
      pop.appendChild(row);
    });
  }
  btn.addEventListener("click", function () {
    if (!pop.hidden) { close(); return; }
    closeOrchPickerPopups({ target: btn });
    pop.hidden = false; btn.setAttribute("aria-expanded", "true");
    var selected = pop.querySelector(".active") || pop.firstChild;
    if (selected) selected.focus();
  });
  wrap.addEventListener("keydown", function (e) {
    if (e.key === "Escape") { close(); btn.focus(); e.stopPropagation(); }
    if (!pop.hidden && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      e.preventDefault();
      var rows = Array.from(pop.querySelectorAll("button")), index = rows.indexOf(document.activeElement);
      rows[(index + (e.key === "ArrowDown" ? 1 : rows.length - 1)) % rows.length].focus();
    }
  });
  document.addEventListener("click", closeOrchPickerPopups);
  wrap.appendChild(btn); wrap.appendChild(pop); container.appendChild(wrap);
}

// supercliOrchPicker renders a model selector: a compact
// button showing the current value plus a dropdown list of known models,
// mirroring the model palette rows (.prow). Clicking a row calls onSave
// with the "provider/model" ref (or "" for the default). defKey names
// the i18n label of that default (main model unless given).
function supercliOrchPicker(container, knobM, onSave, defKey) {
  defKey = defKey || "stats.orchModelDef";
  var wrap = el("span", "orch-pick");
  var btn = el("button", "orch-btn", knobM.raw ? shortKnobValueLabel(knobM.raw) : t(defKey));
  btn.title = knobM.raw ? knobValueLabel(knobM.raw) : t(defKey);
  btn.type = "button";
  var pop = el("div", "orch-pop");
  pop.hidden = true;
  function fill() {
    var cur = knobM.raw || "";
    pop.innerHTML = "";
    var phead = el("div", "phead");
    var search = el("input");
    search.placeholder = t("model.search");
    search.setAttribute("autocomplete", "off");
    phead.appendChild(search);
    var list = el("div", "plist");
    function renderList(filter) {
      list.innerHTML = "";
      var base = el("div", "prow" + (cur === "" ? " active" : ""));
      // For review_model the default entry means "off" (no review).
      base.appendChild(el("span", knobM.key === "review_model" ? "state-dot" : "state-dot on"));
      base.appendChild(i18nEl("span", "pid", defKey));
      base.addEventListener("click", function () {
        if (!base.isConnected || !container.contains(base)) return;
        pop.hidden = true;
        if (cur !== "") onSave("");
      });
      list.appendChild(base);
      // The advisor picker can also switch the second opinion off.
      if (knobM.key === "advisor_model") {
        var offRow = el("div", "prow" + (cur.toLowerCase() === "off" ? " active" : ""));
        offRow.appendChild(el("span", "state-dot"));
        offRow.appendChild(i18nEl("span", "pid", "set.value.off"));
        offRow.addEventListener("click", function () {
          if (!offRow.isConnected || !container.contains(offRow)) return;
          pop.hidden = true;
          if (cur.toLowerCase() !== "off") onSave("off");
        });
        list.appendChild(offRow);
      }
      var shown = 0;
      (modelCache || []).forEach(function (m) {
        if (m.hidden) return;
        if (filter && (m.id + " " + (m.provider || "")).toLowerCase().indexOf(filter) < 0) return;
        shown++;
        var ref = (m.provider && m.provider !== activeProviderID) ? m.provider + "/" + m.id : m.id;
        var rowEl = el("div", "prow" + (ref === cur ? " active" : ""));
        rowEl.appendChild(el("span", "state-dot on"));
        rowEl.appendChild(el("span", "pid", m.id));
        if (m.provider && m.provider !== activeProviderID) rowEl.appendChild(el("span", "pprov", m.provider));
        rowEl.addEventListener("click", function () {
          if (!rowEl.isConnected || !container.contains(rowEl)) return;
          pop.hidden = true;
          if (ref !== cur) onSave(ref);
        });
        list.appendChild(rowEl);
      });
      if (!shown) list.appendChild(el("div", "side-empty", "—"));
    }
    search.addEventListener("input", function () {
      renderList(this.value.trim().toLowerCase());
    });
    renderList("");
    pop.appendChild(phead);
    pop.appendChild(list);
    return search;
  }
  btn.addEventListener("click", function () {
    var search = pop.hidden ? fill() : null;
    pop.hidden = !pop.hidden;
    if (search) search.focus();
  });
  document.addEventListener("click", closeOrchPickerPopups);
  wrap.appendChild(btn);
  wrap.appendChild(pop);
  container.appendChild(wrap);
}


function closeOrchPickerPopups(e) {
  var pickers = document.getElementsByClassName("orch-pick");
  for (var i = 0; i < pickers.length; i++) {
    var wrap = pickers[i];
    if (!wrap.contains(e.target)) {
      var pop = wrap.querySelector(".orch-pop");
      if (pop) {
        pop.hidden = true;
        var btn = wrap.querySelector(".orch-btn");
        if (btn) btn.setAttribute("aria-expanded", "false");
      }
    }
  }
}

// Worker models blocked by a usage limit: "model · limit until 26.11 09:14".
// The server lists only limits that have not reset yet.
function appendUsageLimits(box, limits) {
  (limits || []).forEach(function (limit) {
    var until = new Date(limit.until);
    if (!limit.model || isNaN(until.getTime()) || until.getTime() <= Date.now()) return;
    // "limit · reset in 2 h 14 min · 15:30"
    var row = typeof subscriptionResetText === "function" ?
      statRow(limit.model, t("stats.usageLimitReset").replace("{reset}", subscriptionResetText(until.toISOString()))) :
      statRow(limit.model, t("stats.usageLimitUntil").replace("{time}", until.toLocaleString(typeof ui === "object" && ui && ui.lang || undefined,
        { day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit" })));
    row.classList.add("usage-limit-row");
    row.title = t("stats.usageLimitTip");
    box.appendChild(row);
    // The reset button gets its own right-aligned line under the row; the
    // row keeps the ordinary label/value layout and font.
    if (typeof addResetCreditButton === "function") {
      var actions = el("div", "usage-limit-actions");
      if (addResetCreditButton(actions, null, limit.model)) box.appendChild(actions);
    }
  });
}
