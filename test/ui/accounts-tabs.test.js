'use strict';
import {assert, test, readSource, sourcePath, testDir, createSandbox, runScript, parseHTML} from './harness.js';

// Accounts panel (Konta): one tab per subscription provider; every signed-in
// Claude and ChatGPT account is used in turn, each row shows its rotation
// state (in rotation, limited until, needs a new sign-in, out of rotation)
// with a per-account switch, an always-visible "Add account", rows patched in
// place; Providers shows how many accounts are in rotation and links to the
// right tab. A local fake of the account API only.
const assets = sourcePath(testDir, '../../internal/webgui/assets');
const catalog = JSON.parse(readSource(sourcePath(assets, 'locales/en.json'), 'utf8'));
const clone = value => JSON.parse(JSON.stringify(value));
const tick = async () => { for (let i = 0; i < 8; i++) await new Promise(resolve => setTimeout(resolve, 0)); };
const future = hours => new Date(Date.now() + hours * 3600e3).toISOString();

function claudeAccount(account, email, used, rotation, limitedUntil) {
  return {account, email, logged_in: true, rotation: rotation || 'rotation', ...(limitedUntil ? {limited_until: limitedUntil} : {}), usage: {captured_at: new Date().toISOString(), windows: [
    {id: 'five_hour', window_seconds: 18000, used_percent: used, remaining_percent: 100 - used, resets_at: future(2), stale: false}]}};
}

function fixture() {
  const {document} = parseHTML('<html><body><div id="stats-block"></div><div id="panel"></div></body></html>');
  const timers = [], toasts = [], posts = [], gets = [], saved = [];
  const state = {
    claude: [claudeAccount('default', 'alice@example.test', 10), claudeAccount('account-2', 'bob@example.test', 80)],
    codex: {accounts: [{label: 'default', logged_in: true, rotation: 'rotation', email: 'erin@example.test', plan_type: 'plus'}], pending_logins: [], login_failures: {},
      usage_summary: {accounts: 1, available: 0, exhausted: 0, unknown: 1, stale: 0}},
    providers: [{Name: 'claude', Type: 'claude', BaseURL: 'https://api.anthropic.com/v1', Models: ['claude-sonnet']},
      {Name: 'chatgpt', Type: 'codex', BaseURL: 'https://chatgpt.com/backend-api/codex', Models: []},
      {Name: 'local', Type: 'openai', BaseURL: 'http://127.0.0.1:1234/v1', HasKey: true, Models: []}],
    finishLogin: null, loginURL: '',
  };
  const w = createSandbox({document, window: {}, AbortController,
    ui: {lang: 'en', accountsTab: ''}, sections: {}, currentSection: 'accounts', overlay: {hidden: false},
    activeSessionID: '', activeModelID: '', lastTurn: null, workersSeen: [],
    normalizeLanguage: value => value, t: key => catalog[key] || key,
    setTimeout(fn) { timers.push(fn); return timers.length; }, clearTimeout() {}, setInterval() { return 0; },
  });
  for (const name of ['00-helpers.js', '07-stats.js', '07a-subscription-usage.js', '11d-panel-providers.js', '11da-panel-claude.js', '11e-panel-accounts-mcp.js'])
    runScript(readSource(sourcePath(assets, 'js', name), 'utf8'), w);
  w.panelContent = document.querySelector('#panel');
  w.i18nEl = (tag, cls, key) => w.el(tag, cls, w.t(key));
  w.tn = (key, n) => {
    const forms = Object.fromEntries([...w.t(key).matchAll(/(zero|one|two|few|many|other)\s*\{([^{}]*)\}/g)].map(m => [m[1], m[2]]));
    return (forms[new Intl.PluralRules('en').select(n)] || forms.other).replace(/#/g, String(n));
  };
  w.toast = message => toasts.push(String(message));
  w.saveUI = () => saved.push(w.ui.accountsTab);
  w.requestSubscriptionUsageRefresh = () => Promise.resolve(false);
  w.openPanel = section => { w.currentSection = section; return w.sections[section](); };
  w.j = async (url, opts) => {
    gets.push(url);
    if (url === '/api/claude/accounts') return clone({accounts: state.claude});
    if (url === '/api/codex/accounts') return clone(state.codex);
    if (url.startsWith('/api/claude/login')) {
      assert.equal(opts.method, 'POST');
      state.loginURL = url;
      return new Promise((resolve, reject) => {
        state.finishLogin = account => { if (account) state.claude.push(account); resolve({ok: true, logged_in: true, account: account && account.account}); };
        if (opts.signal) opts.signal.addEventListener('abort', () => { const e = new Error('aborted'); e.name = 'AbortError'; reject(e); });
      });
    }
    if (url === '/api/provider/icons') return [];
    if (url.startsWith('/api/providers')) return clone({providers: state.providers, templates: []});
    throw Error('unexpected request: ' + url);
  };
  w.jpost = async (url, body) => {
    posts.push({url, body: clone(body)});
    if (url === '/api/claude/rotation') {
      state.claude.forEach(a => { if (a.account === body.account) { a.rotation = body.excluded ? 'excluded' : 'rotation'; delete a.limited_until; } });
      return {ok: true};
    }
    if (url === '/api/codex/rotation') {
      state.codex.accounts.forEach(a => { if (a.label === body.label) { a.rotation = body.excluded ? 'excluded' : 'rotation'; delete a.limited_until; } });
      return {ok: true};
    }
    if (url === '/api/claude/logout') { state.claude = state.claude.filter(a => a.account !== body.account); return {ok: true}; }
    if (url === '/api/claude/usage' || url === '/api/claude/refresh') return {ok: true, ...clone(state.claude.find(a => a.account === body.account))};
    if (url === '/api/codex/login') {
      const label = body.add ? 'account-2' : body.label;
      state.codex.pending_logins = [label];
      return {ok: true, started: true, label};
    }
    if (url === '/api/codex/usage') return {ok: true};
    throw Error('unexpected post: ' + url);
  };
  return {w, document, state, timers, toasts, posts, gets, saved, panel: w.panelContent};
}
const rows = panel => [...panel.querySelectorAll('.claude-account-row, .codex-account-row')];
const button = (root, text) => [...root.querySelectorAll('button')].find(b => b.textContent.includes(text));
const stateOf = row => row.querySelector('.acct-state') && row.querySelector('.acct-state').getAttribute('data-rotation');
const noActive = root => {
  assert.equal(root.querySelector('.acct-badge.active, .active-account, .accounts-activate'), null, 'an "active" account is still marked');
  assert.doesNotMatch(root.textContent, /Set as active|Active account|active account/);
};

test('Accounts opens on Claude: every account shows its rotation state and switch, no active account, add always visible', async () => {
  const h = fixture();
  h.state.claude.push(claudeAccount('account-3', 'carol@example.test', 100, 'limited', new Date(2030, 0, 2, 14, 30).toISOString()),
    {account: 'account-4', email: 'dave@example.test', logged_in: false, session_expired: true, rotation: 'reauth'});
  await h.w.sections.accounts();
  const tabs = h.panel.querySelectorAll('.accounts-tabs [role="tab"]');
  assert.equal(tabs.length, 2);
  assert.equal(tabs[0].getAttribute('aria-selected'), 'true');
  assert.match(tabs[0].textContent, /Claude\s*4/);
  assert.match(tabs[1].textContent, /ChatGPT \(Codex\)\s*1/);
  const [alice, bob, carol, dave] = rows(h.panel);
  assert.match(alice.textContent, /alice@example\.test/);
  assert.deepEqual(rows(h.panel).map(stateOf), ['rotation', 'rotation', 'limited', 'reauth']);
  assert.match(alice.textContent, new RegExp(catalog['acct.state.rotation']));
  assert.match(carol.textContent, /Limited until .*30/);
  assert.match(dave.textContent, new RegExp(catalog['acct.state.reauth']));
  assert.ok(button(dave, catalog['claude.relogin']), 'no "Sign in again" on an account that needs it');
  for (const row of [alice, bob, carol]) assert.ok(button(row, catalog['acct.exclude']), 'no "Take out of rotation"');
  assert.equal(button(dave, catalog['acct.exclude']), undefined);
  noActive(h.panel);
  assert.match(h.panel.textContent, new RegExp(catalog['acct.rotationNote'].slice(0, 30)));
  assert.ok(button(h.panel, catalog['acct.add']), 'no "Add account"');
  // One usage section (the ChatGPT tab's layout): summary line and one card
  // per account, with label, state, e-mail and the window bars.
  assert.equal(h.panel.querySelectorAll('.claude-accounts-usage').length, 1);
  const usage = h.panel.querySelector('.claude-accounts-usage');
  assert.equal(usage.querySelector('.usage-section-title').textContent, catalog['claude.usage.title']);
  const cards = usage.querySelectorAll('.account-usage-card');
  assert.deepEqual([...cards].map(c => c.getAttribute('data-account')), ['default', 'account-2', 'account-3', 'account-4']);
  assert.deepEqual([...cards].map(c => c.getAttribute('data-usage-state')), ['available', 'available', 'exhausted', 'unknown']);
  assert.match(cards[1].textContent, /bob@example\.test/);
  const summary = usage.querySelector('.account-usage-summary').textContent;
  for (const [key, n] of [['accounts', 4], ['available', 2], ['exhausted', 1], ['unknown', 1], ['stale', 0]])
    assert.ok(summary.includes(catalog['acct.usage.' + key] + ': ' + n), key + ' count: ' + summary);
  assert.equal(h.panel.querySelector('.codex-accounts'), null, 'ChatGPT rows shown on the Claude tab');
});

test('a limit without a known reset time says "Limit reached"', async () => {
  const h = fixture();
  h.state.claude[1].rotation = 'limited';
  await h.w.sections.accounts();
  assert.match(rows(h.panel)[1].querySelector('.acct-state').textContent, new RegExp('^' + catalog['acct.state.limited'] + '$'));
});

test('switching tabs keeps the tab strip in place and remembers the tab as a portable setting', async () => {
  const h = fixture();
  await h.w.sections.accounts();
  const strip = h.panel.querySelector('.accounts-tabs');
  const reads = h.gets.length;
  h.panel.querySelectorAll('.accounts-tabs [role="tab"]')[1].click();
  assert.equal(h.panel.querySelector('.accounts-tabs'), strip, 'the tab strip was rebuilt');
  assert.equal(h.gets.length, reads, 'a tab switch refetched the accounts');
  assert.equal(h.panel.querySelectorAll('.accounts-tabs [role="tab"]')[1].getAttribute('aria-selected'), 'true');
  assert.ok(h.panel.querySelector('.codex-accounts'));
  assert.equal(h.panel.querySelector('.claude-accounts'), null);
  assert.equal(h.w.ui.accountsTab, 'codex');
  assert.deepEqual(h.saved, ['codex']);
  // A later open starts on the remembered tab.
  await h.w.sections.accounts();
  assert.ok(h.panel.querySelector('.codex-accounts'));
});

test('ChatGPT accounts show their rotation state and switch, never "Active"', async () => {
  const h = fixture();
  h.state.codex.accounts.push({label: 'account-2', logged_in: true, rotation: 'limited', limited_until: new Date(2030, 0, 2, 9, 5).toISOString(), email: 'frank@example.test'},
    {label: 'account-3', logged_in: true, rotation: 'excluded', email: 'gina@example.test'},
    {label: 'account-4', logged_in: false, rotation: 'signed_out'});
  h.w.setAccountsTab('codex');
  await h.w.sections.accounts();
  const list = rows(h.panel);
  assert.equal(list.length, 4);
  assert.deepEqual(list.map(r => r.getAttribute('data-rotation')), ['rotation', 'limited', 'excluded', null]);
  assert.match(list[1].textContent, /Limited until .*05/);
  assert.match(list[2].textContent, new RegExp(catalog['acct.state.excluded']));
  assert.ok(button(list[2], catalog['acct.include']));
  assert.ok(button(list[3], catalog['acct.login']));
  noActive(h.panel);
  assert.match(h.panel.textContent, new RegExp(catalog['acct.rotationNote'].slice(0, 30)));
  assert.ok(button(h.panel, catalog['acct.add']));
  const group = h.panel.querySelector('.codex-accounts');
  button(list[0], catalog['acct.exclude']).click();
  await tick();
  assert.deepEqual(h.posts[0], {url: '/api/codex/rotation', body: {label: 'default', excluded: true}});
  assert.equal(h.panel.querySelector('.codex-accounts'), group, 'the list was rebuilt');
  assert.equal(rows(h.panel)[0].getAttribute('data-rotation'), 'excluded');
  button(rows(h.panel)[2], catalog['acct.include']).click();
  await tick();
  assert.deepEqual(h.posts[1], {url: '/api/codex/rotation', body: {label: 'account-3', excluded: false}});
  assert.equal(rows(h.panel)[2].getAttribute('data-rotation'), 'rotation');
});

test('"Take out of rotation" switches a Claude account off and back on; the list is patched in place', async () => {
  const h = fixture();
  await h.w.sections.accounts();
  const group = h.panel.querySelector('.claude-accounts'), strip = h.panel.querySelector('.accounts-tabs');
  const aliceUsage = h.panel.querySelector('.claude-accounts-usage .account-usage-card');
  button(rows(h.panel)[1], catalog['acct.exclude']).click();
  await tick();
  assert.deepEqual(h.posts[0], {url: '/api/claude/rotation', body: {account: 'account-2', excluded: true}});
  assert.equal(h.panel.querySelector('.claude-accounts'), group, 'the account list was rebuilt');
  assert.equal(h.panel.querySelector('.accounts-tabs'), strip);
  assert.equal(h.panel.querySelector('.claude-accounts-usage .account-usage-card'), aliceUsage, 'usage bars were rebuilt');
  const [alice, bob] = rows(h.panel);
  assert.equal(stateOf(alice), 'rotation');
  assert.equal(stateOf(bob), 'excluded');
  assert.match(bob.textContent, new RegExp(catalog['acct.state.excluded']));
  assert.equal(button(bob, catalog['acct.exclude']), undefined);
  button(bob, catalog['acct.include']).click();
  await tick();
  assert.deepEqual(h.posts[1], {url: '/api/claude/rotation', body: {account: 'account-2', excluded: false}});
  assert.equal(stateOf(rows(h.panel)[1]), 'rotation');
  noActive(h.panel);
});

test('"Add account" signs in a second and third Claude account without replacing one', async () => {
  const h = fixture();
  h.state.claude = [claudeAccount('default', 'alice@example.test', 10)];
  await h.w.sections.accounts();
  const group = h.panel.querySelector('.claude-accounts');
  for (const [label, name] of [['account-2', 'bob'], ['account-3', 'carol']]) {
    button(h.panel, catalog['acct.add']).click();
    await tick();
    assert.match(h.state.loginURL, /^\/api\/claude\/login\?lang=en&add=1$/);
    const adding = h.panel.querySelector('.accounts-add');
    assert.match(adding.textContent, new RegExp(catalog['acct.loggingIn']));
    assert.ok(button(adding, catalog['acct.add']).disabled, 'a second sign-in can start in parallel');
    assert.ok(button(adding, catalog['common.cancel']));
    h.state.finishLogin(claudeAccount(label, name + '@example.test', 20));
    await tick();
    assert.equal(h.panel.querySelector('.claude-accounts'), group, 'the list was rebuilt');
    assert.equal(button(h.panel, catalog['acct.add']).disabled, false, '"Add account" is not available again');
  }
  assert.deepEqual(rows(h.panel).map(r => r.getAttribute('data-account')), ['default', 'account-2', 'account-3']);
  assert.deepEqual(rows(h.panel).map(stateOf), ['rotation', 'rotation', 'rotation'], 'every new account joins the rotation');
  noActive(h.panel);
});

test('a session that expired signs in again into that account', async () => {
  const h = fixture();
  Object.assign(h.state.claude[1], {logged_in: false, session_expired: true, rotation: 'reauth'});
  await h.w.sections.accounts();
  const bob = rows(h.panel)[1];
  assert.ok(bob.querySelector('.claude-session-expired'));
  assert.equal(stateOf(bob), 'reauth');
  assert.equal(button(bob, catalog['acct.exclude']), undefined);
  button(bob, catalog['claude.relogin']).click();
  await tick();
  assert.equal(h.state.loginURL, '/api/claude/login?lang=en&account=account-2');
  assert.match(rows(h.panel)[1].textContent, new RegExp(catalog['acct.loggingIn']));
  button(rows(h.panel)[1], catalog['common.cancel']).click();
  await tick();
  assert.ok(button(rows(h.panel)[1], catalog['claude.relogin']));
});

test('removing a Claude account drops its row and usage in place', async () => {
  const h = fixture();
  await h.w.sections.accounts();
  const group = h.panel.querySelector('.claude-accounts');
  button(rows(h.panel)[0], catalog['acct.delete']).click();
  await tick();
  assert.deepEqual(h.posts[0], {url: '/api/claude/logout', body: {account: 'default'}});
  assert.equal(h.panel.querySelector('.claude-accounts'), group);
  assert.deepEqual(rows(h.panel).map(r => r.getAttribute('data-account')), ['account-2']);
  assert.equal(stateOf(rows(h.panel)[0]), 'rotation');
  assert.equal(h.panel.querySelectorAll('.claude-accounts-usage .account-usage-card').length, 1);
});

test('per-account usage refresh acts on that account only', async () => {
  const h = fixture();
  await h.w.sections.accounts();
  const bobUsage = h.panel.querySelectorAll('.claude-accounts-usage .account-usage-card')[1];
  bobUsage.querySelector('[data-usage-refresh="account"]').click();
  await tick();
  assert.deepEqual(h.posts[0], {url: '/api/claude/usage', body: {account: 'account-2'}});
});

test('Claude and ChatGPT tabs render the same usage component; no token button in the usage header', async () => {
  const h = fixture();
  h.state.codex.accounts[0].last_refresh = '2026-11-25T10:00:00Z';
  h.state.codex.accounts[0].usage = {captured_at: '2026-12-01T14:19:00Z', rate_limits: [{id: 'codex', allowed: true,
    primary: {window_seconds: 18000, used_percent: 20, remaining_percent: 80, resets_at: 1900000000}}]};
  await h.w.sections.accounts();
  const shape = root => ({
    summary: [...root.querySelectorAll('.account-usage-summary > span')].map(n => n.className),
    card: [...root.querySelector('.account-usage-card').children].map(n => n.tagName + '.' + n.className).slice(0, 4),
  });
  const claude = h.panel.querySelector('.account-usage[data-usage-provider="claude"]');
  assert.ok(claude, 'Claude tab without the shared usage component');
  assert.equal(claude.querySelector('[data-claude-action]'), null, 'a token/usage action of the old dashboard');
  assert.equal(button(claude, catalog['acct.refreshTok']), undefined, '"Refresh token" in the usage section');
  assert.equal(claude.querySelector('.subscription-account-name'), null, 'a bare provider label above the bars');
  assert.ok(button(rows(h.panel)[0], catalog['acct.refreshTok']), 'token refresh left the account row');
  assert.ok(button(claude, catalog['acct.usage.refreshAll']), 'two Claude accounts without "Refresh all accounts"');
  assert.equal(claude.querySelectorAll('.codex-usage-window .codex-usage-meter').length, 2);
  assert.match(claude.textContent, new RegExp(catalog['acct.usage.reset'] + ': '));
  const capturedWord = catalog['acct.usage.captured'].replace(' {time}', '');
  assert.ok(claude.querySelector('.account-usage-captured').textContent.startsWith(capturedWord));
  assert.ok(!rows(h.panel)[0].textContent.includes(capturedWord), 'usage time in the Claude row');
  const claudeShape = shape(claude);
  h.panel.querySelectorAll('.accounts-tabs [role="tab"]')[1].click();
  const codex = h.panel.querySelector('.account-usage[data-usage-provider="codex"]');
  assert.ok(codex, 'ChatGPT tab without the shared usage component');
  assert.deepEqual(shape(codex).summary, claudeShape.summary);
  assert.deepEqual(shape(codex).card, claudeShape.card);
  // One account: its card refreshes it; "Refresh all accounts" is for many.
  assert.equal(button(codex, catalog['acct.usage.refreshAll']), undefined);
  // Token time in the row, usage time on the card, one date format.
  const row = rows(h.panel)[0].textContent, card = codex.querySelector('.account-usage-captured').textContent;
  const when = iso => h.w.fmtDateTime(iso);
  assert.ok(row.includes(catalog['acct.tokenRefreshed'].replace('{time}', when('2026-11-25T10:00:00Z'))), 'row: ' + row);
  assert.equal(card, catalog['acct.usage.captured'].replace('{time}', when('2026-12-01T14:19:00Z')));
  assert.ok(!row.includes(capturedWord), 'usage wording in the token row: ' + row);
});

test('"Refresh all accounts" on Claude posts once per signed-in account, then patches in place', async () => {
  const h = fixture();
  await h.w.sections.accounts();
  // Accounts added after the first render (patched in place) are refreshed too.
  h.state.claude.push(claudeAccount('account-3', 'carol@example.test', 30),
    {account: 'account-4', email: 'dave@example.test', logged_in: false, session_expired: true, rotation: 'reauth'});
  await h.w.sections.accounts();
  const usage = h.panel.querySelector('.claude-accounts-usage'), card = usage.querySelector('.account-usage-card');
  const reads = h.gets.length;
  h.state.claude[0].usage.windows[0].used_percent = 55; h.state.claude[0].usage.windows[0].remaining_percent = 45;
  button(usage, catalog['acct.usage.refreshAll']).click();
  await tick();
  assert.deepEqual(h.posts, ['default', 'account-2', 'account-3'].map(account => ({url: '/api/claude/usage', body: {account}})));
  assert.ok(h.gets.length > reads, 'accounts not re-read after the refresh');
  assert.equal(h.panel.querySelector('.claude-accounts-usage'), usage, 'usage section rebuilt');
  assert.equal(usage.querySelector('.account-usage-card'), card, 'card rebuilt');
  assert.match(card.textContent, /45%/);
  // A single account: no "Refresh all accounts".
  h.state.claude = [claudeAccount('default', 'alice@example.test', 10)];
  await h.w.sections.accounts();
  assert.equal(button(h.panel.querySelector('.claude-accounts-usage'), catalog['acct.usage.refreshAll']), undefined);
  assert.ok(button(h.panel.querySelector('.claude-accounts-usage'), catalog['acct.usage.refresh']));
});

test('ChatGPT "Add account" asks for a new account and follows its pending sign-in', async () => {
  const h = fixture();
  h.w.setAccountsTab('codex');
  await h.w.sections.accounts();
  button(h.panel, catalog['acct.add']).click();
  await tick();
  assert.deepEqual(h.posts[0], {url: '/api/codex/login', body: {add: true}});
  const pending = rows(h.panel).find(r => r.getAttribute('data-account') === 'account-2');
  assert.ok(pending, 'the new sign-in is not listed');
  assert.match(pending.textContent, new RegExp(catalog['acct.loggingIn']));
  assert.ok(button(h.panel, catalog['acct.add']), '"Add account" hidden during a sign-in');
  // Still signing in: the watch keeps polling.
  await h.timers.pop()(); await tick();
  assert.equal(h.timers.length, 1);
  // The sign-in failed before anything was saved: said once, watch ends.
  h.state.codex.pending_logins = [];
  h.state.codex.login_failures = {'account-2': 'access denied'};
  await h.timers.pop()(); await tick();
  assert.ok(h.toasts.some(m => /access denied/.test(m)), 'a failed new sign-in was not reported');
  assert.equal(h.timers.length, 0, 'still polling after the failure');
  const failed = rows(h.panel).find(r => r.getAttribute('data-account') === 'account-2');
  assert.match(failed.textContent, /access denied/);
  // Retry, then success: the account appears.
  button(failed, catalog['acct.login']).click();
  await tick();
  assert.deepEqual(h.posts.at(-1), {url: '/api/codex/login', body: {label: 'account-2'}});
  h.state.codex.pending_logins = []; h.state.codex.login_failures = {};
  h.state.codex.accounts.push({label: 'account-2', logged_in: true, email: 'frank@example.test'});
  await h.timers.pop()(); await tick();
  assert.ok(h.toasts.includes(catalog['acct.loginDone']));
  assert.equal(rows(h.panel).length, 2);
});

test('Providers shows how many accounts are in rotation and links to the Accounts tab, with no sign-in there', async () => {
  const h = fixture();
  h.state.claude[1].rotation = 'limited';
  h.state.claude.push(claudeAccount('account-3', 'carol@example.test', 5));
  h.state.codex.accounts.push({label: 'account-2', logged_in: true, rotation: 'rotation', email: 'frank@example.test'});
  h.w.currentSection = 'providers';
  await h.w.renderProvidersList();
  const row = name => h.panel.querySelector('.list-row[data-provider="' + name + '"]');
  assert.match(row('claude').querySelector('.lr-sub').textContent, /2 accounts in rotation/);
  assert.doesNotMatch(row('claude').textContent, /Account: |@example\.test/);
  assert.doesNotMatch(row('claude').textContent, new RegExp(catalog['prov.noKey'] + '|' + catalog['claude.account']));
  assert.match(row('chatgpt').querySelector('.lr-sub').textContent, /2 accounts in rotation/);
  assert.match(row('local').querySelector('.lr-sub').textContent, new RegExp(catalog['prov.key']));
  assert.equal(row('local').querySelector('.provider-accounts-link'), null);
  assert.ok(row('claude').querySelector('.provider-accounts-link'));
  assert.equal(button(row('claude'), catalog['common.edit']), undefined, 'Claude still opens a sign-in screen');
  assert.equal(button(row('claude'), catalog['claude.login']), undefined);
  // One ChatGPT account: counted, not named; none signed in: said so.
  h.state.codex.accounts = h.state.codex.accounts.slice(0, 1);
  await h.w.renderProvidersList();
  assert.match(row('chatgpt').querySelector('.lr-sub').textContent, /1 account in rotation/);
  h.state.claude = [];
  await h.w.renderProvidersList();
  assert.match(row('claude').querySelector('.lr-sub').textContent, new RegExp(catalog['prov.noAccount']));
  // "Manage in Accounts" opens the right tab.
  row('chatgpt').querySelector('.provider-accounts-link').click();
  await tick();
  assert.equal(h.w.currentSection, 'accounts');
  assert.equal(h.w.ui.accountsTab, 'codex');
  assert.ok(h.panel.querySelector('.codex-accounts'));
  assert.equal(h.panel.querySelector('.accounts-tabs [aria-selected="true"]').getAttribute('data-accounts-tab'), 'codex');
});

test('Polish wording of the account actions', () => {
  const pl = JSON.parse(readSource(sourcePath(assets, 'locales/pl.json'), 'utf8'));
  assert.equal(pl['acct.add'], 'Dodaj konto');
  assert.equal(pl['acct.state.rotation'], 'W rotacji');
  assert.equal(pl['acct.state.limitedUntil'], 'Limit do {time}');
  assert.equal(pl['acct.state.limited'], 'Limit osiągnięty');
  assert.equal(pl['acct.state.reauth'], 'Wymaga ponownego logowania');
  assert.equal(pl['acct.state.excluded'], 'Wyłączone z rotacji');
  assert.equal(pl['acct.exclude'], 'Wyłącz z rotacji');
  assert.equal(pl['acct.include'], 'Włącz do rotacji');
  assert.equal(pl['acct.activate'], undefined);
  assert.equal(pl['prov.manageAccounts'], 'Zarządzaj w Kontach');
});
