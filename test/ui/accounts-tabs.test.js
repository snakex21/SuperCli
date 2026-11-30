'use strict';
import {assert, test, readSource, sourcePath, testDir, createSandbox, runScript, parseHTML} from './harness.js';

// Accounts panel (Konta): one tab per subscription provider, several Claude
// accounts with one active, ChatGPT accounts in rotation, an always-visible
// "Add account", rows patched in place; Providers shows the account in use
// and links to the right tab. A local fake of the account API only.
const assets = sourcePath(testDir, '../../internal/webgui/assets');
const catalog = JSON.parse(readSource(sourcePath(assets, 'locales/en.json'), 'utf8'));
const clone = value => JSON.parse(JSON.stringify(value));
const tick = async () => { for (let i = 0; i < 8; i++) await new Promise(resolve => setTimeout(resolve, 0)); };
const future = hours => new Date(Date.now() + hours * 3600e3).toISOString();

function claudeAccount(account, email, used, active) {
  return {account, email, logged_in: true, active, usage: {captured_at: new Date().toISOString(), windows: [
    {id: 'five_hour', window_seconds: 18000, used_percent: used, remaining_percent: 100 - used, resets_at: future(2), stale: false}]}};
}

function fixture() {
  const {document} = parseHTML('<html><body><div id="stats-block"></div><div id="panel"></div></body></html>');
  const timers = [], toasts = [], posts = [], gets = [], saved = [];
  const state = {
    claude: [claudeAccount('default', 'alice@example.test', 10, true), claudeAccount('account-2', 'bob@example.test', 80, false)],
    codex: {accounts: [{label: 'default', logged_in: true, email: 'erin@example.test', plan_type: 'plus'}], pending_logins: [], login_failures: {},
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
    if (url === '/api/claude/accounts') {
      const active = state.claude.find(a => a.active);
      return clone({active: active ? active.account : '', accounts: state.claude});
    }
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
    if (url === '/api/claude/activate') { state.claude.forEach(a => { a.active = a.account === body.account; }); return {ok: true, active: body.account}; }
    if (url === '/api/claude/logout') {
      const removed = state.claude.find(a => a.account === body.account);
      state.claude = state.claude.filter(a => a !== removed);
      if (removed && removed.active && state.claude.length) state.claude[0].active = true;
      return {ok: true};
    }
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

test('Accounts opens on Claude: rows, active marker, "Set as active" on the others, add always visible', async () => {
  const h = fixture();
  await h.w.sections.accounts();
  const tabs = h.panel.querySelectorAll('.accounts-tabs [role="tab"]');
  assert.equal(tabs.length, 2);
  assert.equal(tabs[0].getAttribute('aria-selected'), 'true');
  assert.match(tabs[0].textContent, /Claude\s*2/);
  assert.match(tabs[1].textContent, /ChatGPT \(Codex\)\s*1/);
  const [alice, bob] = rows(h.panel);
  assert.match(alice.textContent, /alice@example\.test/);
  assert.ok(alice.querySelector('.acct-badge.active'), 'active account is not marked');
  assert.equal(button(alice, catalog['acct.activate']), undefined, 'the active account offers "Set as active"');
  assert.equal(bob.querySelector('.acct-badge.active'), null);
  assert.ok(button(bob, catalog['acct.activate']));
  assert.ok(button(h.panel, catalog['acct.add']), 'no "Add account"');
  // One usage section per account, each titled with that account.
  const usage = h.panel.querySelectorAll('.claude-usage');
  assert.equal(usage.length, 2);
  assert.match(usage[1].querySelector('.usage-section-title').textContent, /bob@example\.test/);
  assert.equal(usage[1].getAttribute('data-claude-account'), 'account-2');
  assert.equal(h.panel.querySelector('.codex-accounts'), null, 'ChatGPT rows shown on the Claude tab');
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

test('ChatGPT accounts are marked "in rotation", never "Active", and offer no switch', async () => {
  const h = fixture();
  h.state.codex.accounts.push({label: 'account-2', logged_in: true, email: 'frank@example.test'});
  h.w.setAccountsTab('codex');
  await h.w.sections.accounts();
  const list = rows(h.panel);
  assert.equal(list.length, 2);
  list.forEach(row => assert.ok(row.querySelector('.acct-badge.rotation'), 'rotation marker missing'));
  assert.equal(h.panel.querySelector('.acct-badge.active'), null);
  assert.equal(button(h.panel, catalog['acct.activate']), undefined);
  assert.match(h.panel.textContent, new RegExp(catalog['acct.rotationHint'].slice(0, 20).replace(/[()]/g, '.')));
  assert.ok(button(h.panel, catalog['acct.add']));
});

test('"Set as active" switches the Claude account; the list is patched in place', async () => {
  const h = fixture();
  await h.w.sections.accounts();
  const group = h.panel.querySelector('.claude-accounts'), strip = h.panel.querySelector('.accounts-tabs');
  const aliceUsage = h.panel.querySelector('.claude-usage');
  button(rows(h.panel)[1], catalog['acct.activate']).click();
  await tick();
  assert.deepEqual(h.posts[0], {url: '/api/claude/activate', body: {account: 'account-2'}});
  assert.equal(h.panel.querySelector('.claude-accounts'), group, 'the account list was rebuilt');
  assert.equal(h.panel.querySelector('.accounts-tabs'), strip);
  assert.equal(h.panel.querySelector('.claude-usage'), aliceUsage, 'usage bars were rebuilt');
  const [alice, bob] = rows(h.panel);
  assert.equal(alice.querySelector('.acct-badge.active'), null);
  assert.ok(bob.querySelector('.acct-badge.active'));
  assert.ok(button(alice, catalog['acct.activate']));
  assert.ok(h.toasts.some(m => m.includes('bob@example.test')));
});

test('"Add account" signs in a second and third Claude account without replacing one', async () => {
  const h = fixture();
  h.state.claude = [claudeAccount('default', 'alice@example.test', 10, true)];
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
    h.state.finishLogin(claudeAccount(label, name + '@example.test', 20, false));
    await tick();
    assert.equal(h.panel.querySelector('.claude-accounts'), group, 'the list was rebuilt');
    assert.equal(button(h.panel, catalog['acct.add']).disabled, false, '"Add account" is not available again');
  }
  assert.deepEqual(rows(h.panel).map(r => r.getAttribute('data-account')), ['default', 'account-2', 'account-3']);
  assert.ok(rows(h.panel)[0].querySelector('.acct-badge.active'), 'adding an account changed the active one');
});

test('a session that expired signs in again into that account', async () => {
  const h = fixture();
  Object.assign(h.state.claude[1], {logged_in: false, session_expired: true});
  await h.w.sections.accounts();
  const bob = rows(h.panel)[1];
  assert.ok(bob.querySelector('.claude-session-expired'));
  assert.equal(button(bob, catalog['acct.activate']), undefined);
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
  assert.ok(rows(h.panel)[0].querySelector('.acct-badge.active'), 'another account took over');
  assert.equal(h.panel.querySelectorAll('.claude-usage').length, 1);
});

test('per-account usage refresh acts on that account only', async () => {
  const h = fixture();
  await h.w.sections.accounts();
  const bobUsage = h.panel.querySelectorAll('.claude-usage')[1];
  bobUsage.querySelector('[data-claude-action="usage"]').click();
  await tick();
  assert.deepEqual(h.posts[0], {url: '/api/claude/usage', body: {account: 'account-2'}});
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

test('Providers shows the account in use and links to the Accounts tab, with no sign-in there', async () => {
  const h = fixture();
  h.state.claude.forEach(a => { a.active = a.account === 'account-2'; });
  h.state.codex.accounts.push({label: 'account-2', logged_in: true, email: 'frank@example.test'});
  h.w.currentSection = 'providers';
  await h.w.renderProvidersList();
  const row = name => h.panel.querySelector('.list-row[data-provider="' + name + '"]');
  assert.match(row('claude').querySelector('.lr-sub').textContent, /Account: bob@example\.test/);
  assert.doesNotMatch(row('claude').textContent, new RegExp(catalog['prov.noKey'] + '|' + catalog['claude.account']));
  assert.match(row('chatgpt').querySelector('.lr-sub').textContent, /2 accounts in rotation/);
  assert.match(row('local').querySelector('.lr-sub').textContent, new RegExp(catalog['prov.key']));
  assert.equal(row('local').querySelector('.provider-accounts-link'), null);
  assert.equal(button(row('claude'), catalog['common.edit']), undefined, 'Claude still opens a sign-in screen');
  assert.equal(button(row('claude'), catalog['claude.login']), undefined);
  // One ChatGPT account: its name; none: said so.
  h.state.codex.accounts = h.state.codex.accounts.slice(0, 1);
  await h.w.renderProvidersList();
  assert.match(row('chatgpt').querySelector('.lr-sub').textContent, /Account: erin@example\.test/);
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
  assert.equal(pl['acct.activate'], 'Ustaw jako aktywne');
  assert.equal(pl['acct.active'], 'Aktywne');
  assert.equal(pl['prov.manageAccounts'], 'Zarządzaj w Kontach');
});
