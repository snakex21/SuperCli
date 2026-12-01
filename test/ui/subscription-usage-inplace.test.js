'use strict';
import {assert, test, readSource, sourcePath, testDir, createSandbox, runScript, parseHTML} from './harness.js';

const assets = sourcePath(testDir, '../../internal/webgui/assets');
const catalog = JSON.parse(readSource(sourcePath(assets, 'locales/en.json'), 'utf8'));
function fixture() {
  const {document} = parseHTML('<html><body><div id="stats-block"></div><div id="panel"></div></body></html>');
  const w = createSandbox({document, window: {}, AbortController,
    ui: {lang: 'en'}, activeSessionID: 'one', activeModelID: 'model', sections: {},
    lastTurn: null, workersSeen: [], normalizeLanguage: value => value, t: key => catalog[key] || key,
    setTimeout() { return 0; }, clearTimeout() {}, setInterval() { return 0; },
  });
  for (const name of ['00-helpers.js', '07-stats.js', '07a-subscription-usage.js', '11da-panel-claude.js', '11e-panel-accounts-mcp.js'])
    runScript(readSource(sourcePath(assets, 'js', name), 'utf8'), w);
  w.i18nEl = (tag, cls, key) => w.el(tag, cls, w.t(key));
  w.requestSubscriptionUsageRefresh = () => Promise.resolve(false);
  return {w, document};
}
const future = seconds => new Date(Date.now() + seconds * 1000).toISOString();
// The ChatGPT backend's placeholder secondary window: 0 %, no duration, no reset.
const placeholder = {id: 'secondary', window_seconds: 0, used_percent: 0, remaining_percent: 100, resets_at: null, stale: false};
function chatgpt(used) {
  return {provider: 'ChatGPT', provider_type: 'codex', account: 'default', windows: [
    {id: 'primary', window_seconds: 604800, used_percent: used, remaining_percent: 100 - used, resets_at: future(86400), stale: false},
    placeholder,
  ]};
}

test('subscription bars update in place: same nodes, new width and text', () => {
  const {w, document} = fixture(), host = document.querySelector('#panel');
  const summary = w.renderSubscriptionSummary([chatgpt(37)], false);
  host.appendChild(summary);
  const fill = summary.querySelector('.subscription-meter > span'), line = summary.querySelector('.subscription-window-line strong');
  assert.equal(fill.style.width, '63%');
  const same = w.updateSubscriptionSummary(summary, [chatgpt(52)], false);
  assert.equal(same, summary);
  assert.equal(summary.querySelector('.subscription-meter > span'), fill, 'the bar node is kept');
  assert.ok(fill.isConnected);
  assert.equal(fill.style.width, '48%');
  assert.equal(summary.querySelector('.subscription-window-line strong'), line);
  assert.match(line.textContent, /48/);
  assert.equal(summary.querySelector('.subscription-meter').getAttribute('aria-valuenow'), '48');
});

test('placeholder ChatGPT window is hidden; a real one without duration is labelled', () => {
  const {w} = fixture();
  const summary = w.renderSubscriptionSummary([chatgpt(37)], false);
  assert.equal(summary.querySelectorAll('.subscription-window').length, 1);
  assert.doesNotMatch(summary.textContent, new RegExp(catalog['acct.usage.windowUnknown']));
  const extra = {...placeholder, used_percent: 12, remaining_percent: 88};
  const labelled = w.renderSubscriptionSummary([{...chatgpt(37), windows: [chatgpt(37).windows[0], extra]}], false);
  assert.equal(labelled.querySelectorAll('.subscription-window').length, 2);
  assert.match(labelled.textContent, new RegExp(catalog['acct.usage.windowAdditional']));
  const dashboard = w.renderCodexUsageDashboard({accounts: [{label: 'default', logged_in: true, usage: {rate_limits: [{id: 'codex',
    primary: {window_seconds: 604800, used_percent: 37, remaining_percent: 63, resets_at: 1900000000},
    secondary: {window_seconds: null, used_percent: 0, remaining_percent: 100, resets_at: null}}]}}], usage_summary: {}});
  assert.equal(dashboard.querySelectorAll('.codex-usage-window').length, 1);
  assert.doesNotMatch(dashboard.textContent, new RegExp(catalog['acct.usage.windowUnknown']));
});

test('sidebar statistics refresh patches the subscription block instead of rebuilding it', async () => {
  const {w, document} = fixture();
  let used = 37;
  w.j = url => {
    if (url === '/api/config') return Promise.resolve({knobs: []});
    if (url.startsWith('/api/stats')) return Promise.resolve({cost: {state: 'subscription'}, subscription_usage: [chatgpt(used)]});
    throw Error('unexpected request: ' + url);
  };
  await w.renderStats();
  const block = document.querySelector('.side-cost'), fill = block.querySelector('.subscription-meter > span');
  assert.ok(fill); assert.equal(fill.style.width, '63%');
  let opened = '';
  w.openPanel = section => { opened = section; };
  used = 80;
  await w.renderStats();
  assert.equal(document.querySelector('.side-cost'), block, 'the block stays connected');
  assert.equal(block.querySelector('.subscription-meter > span'), fill, 'the bar stays connected');
  assert.equal(fill.style.width, '20%');
  assert.ok(block.querySelector('.subscription-meter').classList.contains('low') === false);
  assert.equal(document.querySelectorAll('.side-cost').length, 1);
  block.click();
  assert.equal(opened, 'usage');
});

test('dashboard refresh patches the shown Codex section in place', async () => {
  const {w, document} = fixture(), host = document.querySelector('#panel');
  const data = used => ({accounts: [{label: 'default', logged_in: true, usage: {rate_limits: [{id: 'codex',
    primary: {window_seconds: 604800, used_percent: used, remaining_percent: 100 - used, resets_at: 1900000000}}]}}],
    usage_summary: {accounts: 1, available: 1, exhausted: 0, unknown: 0, stale: 0}});
  const root = w.renderCodexUsageDashboard(data(10));
  host.appendChild(root);
  const fill = root.querySelector('.codex-usage-meter > span');
  w.jpost = async () => data(70);
  w.toast = () => {};
  // One account: its card's "Refresh usage" (no "Refresh all accounts").
  assert.equal(root.querySelector('.usage-section-head button'), null);
  root.querySelector('.codex-usage-account-head button').click();
  for (let i = 0; i < 6; i++) await Promise.resolve();
  assert.equal(host.firstChild, root);
  assert.equal(root.querySelector('.codex-usage-meter > span'), fill);
  assert.equal(fill.style.width, '30%');
});

// Two pooled ChatGPT accounts: a 5-hour and a weekly bar each, with used %,
// "reset in … · time", the plan name, and the error line of a failed refresh.
test('two ChatGPT accounts show 5-hour and weekly usage, plan, reset and error', () => {
  const {w} = fixture();
  const account = (label, plan, fiveUsed, weekUsed, error) => ({provider: 'ChatGPT', provider_type: 'codex', account: label, plan, error, windows: [
    {id: 'primary', window_seconds: 18000, used_percent: fiveUsed, remaining_percent: 100 - fiveUsed, resets_at: future(2 * 3600 + 14 * 60 + 20), stale: false},
    {id: 'secondary', window_seconds: 604800, used_percent: weekUsed, remaining_percent: 100 - weekUsed, resets_at: future(3 * 86400 + 3600), stale: false},
  ]});
  const summary = w.renderSubscriptionSummary([account('work', 'pro', 37, 12), account('home', 'plus', 96, 80, 'http 401: token expired')], false);
  const cards = summary.querySelectorAll('.subscription-summary-account');
  assert.equal(cards.length, 2);
  assert.equal(cards[0].querySelectorAll('.subscription-window').length, 2);
  assert.match(cards[0].textContent, /ChatGPT · work · plan pro/);
  assert.match(cards[0].textContent, /5 h|5h/);
  assert.match(cards[0].textContent, /used 37%/);
  assert.match(cards[0].textContent, /reset in 2 h 14 min · /);
  assert.match(cards[0].textContent, /reset in 3 d 1 h · /);
  assert.equal(cards[0].querySelector('.subscription-error'), null);
  assert.match(cards[1].textContent, /plan plus/);
  assert.ok(cards[1].querySelector('.subscription-meter.low'), 'an almost used-up window is marked');
  const error = cards[1].querySelector('.subscription-error');
  assert.ok(error, 'no error line for a failed refresh');
  assert.match(error.textContent, /Could not refresh usage: http 401: token expired/);
});

test('reset text: minutes, hours and days', () => {
  const {w} = fixture();
  const now = Date.parse('2026-11-28T10:00:00Z');
  assert.match(w.subscriptionResetText(new Date(now + 45 * 60000).toISOString(), now), /^reset in 45 min · /);
  assert.match(w.subscriptionResetText(new Date(now + 134 * 60000).toISOString(), now), /^reset in 2 h 14 min · /);
  assert.match(w.subscriptionResetText(new Date(now + (2 * 1440 + 60) * 60000).toISOString(), now), /^reset in 2 d 1 h · /);
});

// Banked resets: count and nearest expiry, button enabled only below 80% left.
test('reset credits: count, expiry and the 80% rule', async () => {
  const {w} = fixture();
  w.j = async () => ({available_count: 2, next_expires_at: '2026-12-03T00:00:00Z'});
  const at = (remaining) => ({provider: 'ChatGPT', provider_type: 'codex', account: 'work', reset_credits: 2, windows: [
    {id: 'primary', window_seconds: 18000, used_percent: 100 - remaining, remaining_percent: remaining, resets_at: future(3600), stale: false}]});
  const high = w.renderSubscriptionSummary([at(85)], false);
  const button = high.querySelector('.reset-credit-use');
  assert.ok(button && button.disabled, 'enabled with 85% left');
  assert.equal(button.title, catalog['reset.tooEarly']);
  assert.match(high.textContent, /Limit resets: 2/);
  const low = w.renderSubscriptionSummary([at(30)], false);
  assert.equal(low.querySelector('.reset-credit-use').disabled, false);
  await new Promise(r => setTimeout(r, 0));
  assert.match(low.querySelector('.reset-credits-text').textContent, /next expires/);
  const none = w.renderSubscriptionSummary([{...at(30), reset_credits: 0}], false);
  assert.equal(none.querySelector('.reset-credit-use'), null, 'a button without credits');
});

// The limit plaque offers "Use reset (2 left)"; one confirmation, the same
// redeem id on a retry, and after a reset the plaque's follow-up (resume)
// runs. Nothing is redeemed without the click.
test('limit plaque: reset button with count, confirmation, retry id, then resume', async () => {
  const {w, document} = fixture();
  const posts = [];
  let fail = true;
  w.jpost = async (url, body) => {
    posts.push({url, body});
    if (fail) { fail = false; throw new Error('offline'); }
    return {code: 'reset', windows_reset: 2, left: 1};
  };
  let confirms = 0;
  w.appConfirm = async () => { confirms++; return true; };
  w.toast = () => {};
  w.requestSubscriptionUsageRefresh = () => Promise.resolve(false);
  w.renderStats = () => {};
  w.noteResetCreditsStats([{provider: 'ChatGPT', provider_type: 'codex', account: 'work', reset_credits: 2, windows: [
    {id: 'primary', window_seconds: 18000, used_percent: 100, remaining_percent: 0, resets_at: future(3600), stale: false}]}], null);
  assert.equal(posts.length, 0, 'redeemed without a click');
  const plaque = document.createElement('div');
  document.body.appendChild(plaque);
  let resumed = 0;
  const button = w.addResetCreditButton(plaque, () => { resumed++; });
  assert.ok(button);
  assert.match(button.textContent, /Use reset \(2 left\)/);
  const click = () => new Promise(r => { button.dispatchEvent(new w.window.MouseEvent ? new w.window.MouseEvent('click', {bubbles: true}) : new Event('click', {bubbles: true})); setTimeout(r, 20); });
  await w.redeemResetCreditFlow(w.resetCreditBestAccount()); // first try fails (offline)
  const code = await w.redeemResetCreditFlow(w.resetCreditBestAccount());
  assert.equal(code, 'reset');
  assert.equal(confirms, 2);
  assert.equal(posts.length, 2);
  assert.equal(posts[0].body.redeem_request_id, posts[1].body.redeem_request_id, 'a retry must reuse the redeem id');
  button._onReset();
  assert.equal(resumed, 1, 'no resume after the reset');
  void click;
});
