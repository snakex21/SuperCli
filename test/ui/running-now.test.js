import {assert, test, readSource, sourcePath, testDir, createSandbox, runScript, parseHTML} from './harness.js';
const assets = sourcePath(testDir, '../../internal/webgui/assets');
const english = JSON.parse(readSource(sourcePath(assets, 'locales/en.json'), 'utf8'));
const index = readSource(sourcePath(assets, 'index.html'), 'utf8');

// "Running now": conversations working in any project, from the sync stream.
// The list must update in place (rows added/removed one by one, text only
// where it changed), never be rebuilt.
function harness() {
  const {document} = parseHTML('<html><body><aside id="sidebar"><div class="sidebar-head"></div>' +
    '<section id="running-now" hidden><div class="side-label">Running now</div><div class="side-list" id="running-now-list"></div></section>' +
    '<div id="project-list"></div><button id="add-project"></button></aside></body></html>');
  const calls = [], timers = new Map(); let timerID = 0;
  const tn = (key, n) => {
    const forms = {}; const re = /(zero|one|two|few|many|other)\s*\{([^{}]*)\}/g; let m;
    while ((m = re.exec(english[key] || ''))) forms[m[1]] = m[2];
    return (n === 1 ? forms.one : forms.other).replace(/#/g, String(n));
  };
  const c = createSandbox({console, Date, Promise, Object, String, Math, document,
    window: {addEventListener() {}}, setTimeout() { return 0; }, clearTimeout() {},
    setInterval(fn) { const id = ++timerID; timers.set(id, fn); return id; }, clearInterval(id) { timers.delete(id); },
    $: sel => document.querySelector(sel),
    el(tag, cls, text) { const e = document.createElement(tag); if (cls) e.className = cls; if (text != null) e.textContent = text; return e; },
    t: key => english[key] || key, tn, fmtCompactNumber: n => n >= 1000 ? (n / 1000).toFixed(1) + 'K' : String(n),
    newChatTurnID: () => 'this-client', activeSessionID: '', activeRun: null, detachedRuns: {},
    streaming: false, projectEpoch: 0, syncListPending: true,
    syncSettleTranscriptScroll() {}, loadSessions() {}, loadProjects() {}, loadPromptQueue() {},
    resumeSession: async id => { calls.push(['resume', id]); return true; },
    checkHealth: async () => { calls.push(['health']); }, newSession() { calls.push(['new']); },
    toast: message => calls.push(['toast', message]),
    jpost: async (url, body) => { calls.push([url, body]); return {}; },
    j: async () => ({projects: [{path: '/b', name: 'Project B', cwd: true}]}),
  });
  runScript(readSource(sourcePath(assets, 'js/05b-sync.js'), 'utf8'), c);
  runScript(readSource(sourcePath(assets, 'js/09-projects.js'), 'utf8'), c);
  c.i18nEl = (tag, cls, key) => c.el(tag, cls, english[key]);
  c.syncLoadSessions = () => {}; c.syncRefreshView = () => {}; c.syncRecoverSession = () => {};
  c.syncSettleTranscriptScroll = () => {}; c.syncLoadProjects = () => {};
  c.renderBackgroundAgents = () => {};
  c.runningNowProjectPath = '/b';
  const list = document.querySelector('#running-now-list');
  const rows = () => [...list.children];
  const text = row => ({
    title: row.querySelector('.running-now-title').textContent,
    project: row.querySelector('.running-now-project').textContent,
    here: row.querySelector('.running-now-here').hidden ? '' : row.querySelector('.running-now-here').textContent,
    status: row.querySelector('.running-now-status').textContent,
    counters: row.querySelector('.running-now-counters').textContent,
  });
  return {c, document, list, rows, text, calls, timers};
}
function info(id, project, overrides = {}) {
  return {session_id: id, turn_id: 'turn-' + id, client_id: 'other-client', project_path: project,
    project_name: 'Project ' + project.slice(1).toUpperCase(), title: 'Conversation ' + id, state: 'running',
    started_at_ms: Date.now() - 125000, ...overrides};
}
function watch(c, node) {
  const observer = new node.ownerDocument.defaultView.MutationObserver(() => {});
  observer.observe(node, {childList: true, subtree: true, characterData: true, attributes: true});
  return observer;
}

test('the section sits above the side tabs, outside every tab, hidden by default', () => {
  const sidebar = index.slice(index.indexOf('<aside class="sidebar"'), index.indexOf('</aside>'));
  const section = sidebar.indexOf('id="running-now"');
  assert.ok(section > sidebar.indexOf('sidebar-head') && section < sidebar.indexOf('id="tab-stats"'));
  assert.match(sidebar, /<section class="running-now" id="running-now" hidden/);
  assert.doesNotMatch(index, /running-elsewhere/);
});

test('lists running conversations of every project, the open project marked, workers-only included', () => {
  const {c, document, rows, text, timers} = harness(); const serverNow = Date.now() + 60000;
  c.syncHandleFrame({type: 'snapshot', server_now_ms: serverNow,
    runs: [info('a', '/a', {started_at_ms: serverNow - 125000}), info('b', '/b', {started_at_ms: serverNow - 5000})],
    background: {w: 2}, workers: [{session_id: 'w', count: 2, project_path: '/c', project_name: 'Project C',
      title: 'Worker chat', started_at_ms: serverNow - 60000, steps: 3, tok_in: 1500, tok_out: 500}]});
  assert.equal(document.querySelector('#running-now').hidden, false);
  assert.deepEqual(rows().map(r => r.dataset.sessionId), ['a', 'w', 'b'], 'ordered by start');
  assert.deepEqual(text(rows()[0]), {title: 'Conversation a', project: 'Project A', here: '', status: 'Generating', counters: '2:05'});
  assert.deepEqual(text(rows()[1]), {title: 'Worker chat', project: 'Project C', here: '', status: '2 workers running', counters: '1:00 · 3 steps · 2.0K tok'});
  assert.equal(text(rows()[2]).here, 'this project');
  assert.ok(rows()[2].classList.contains('current-project'));
  assert.ok(!rows()[0].classList.contains('current-project'));
  assert.match(rows()[0].getAttribute('aria-label'), /Open running conversation: Conversation a — Project A/);
  assert.equal(timers.size, 1, 'one clock while something runs');
});

test('outside any project every running conversation is listed', () => {
  const {c, rows, text} = harness(); c.runningNowProjectPath = '';
  c.syncHandleFrame({type: 'snapshot', runs: [info('a', '/a'), info('b', '/b')]});
  assert.equal(rows().length, 2);
  assert.ok(rows().every(r => text(r).here === ''));
});

test('status, steps and tokens update in place: same rows, no rebuild', () => {
  const {c, list, rows, text, timers} = harness();
  const a = info('a', '/a'), b = info('b', '/x');
  c.syncHandleFrame({type: 'snapshot', runs: [a, b]});
  const before = rows(), titleNode = before[0].querySelector('.running-now-title');
  const observer = watch(c, list);
  c.syncHandleFrame({...a, type: 'run_updated', tool: 'bash', steps: 4, tok_in: 12000, tok_out: 300});
  assert.equal(text(rows()[0]).status, 'Tool: bash');
  assert.match(text(rows()[0]).counters, /· 4 steps · 12\.3K tok$/);
  c.syncHandleFrame({...a, type: 'run_updated', state: 'waiting_answer', steps: 5});
  assert.equal(text(rows()[0]).status, 'Waiting for an answer');
  c.syncHandleFrame({type: 'background_agents', session_id: 'a', count: 1});
  assert.equal(text(rows()[0]).status, 'Waiting for an answer · 1 worker running');
  [...timers.values()].forEach(fn => fn()); // a clock tick
  const records = observer.takeRecords();
  assert.ok(records.length > 0);
  assert.ok(records.every(r => r.type !== 'childList' || r.target !== list), 'no row added, removed or moved');
  assert.ok(records.every(r => r.type !== 'childList' || [...r.addedNodes, ...r.removedNodes].every(n => n.nodeType === 3)),
    'only text changes inside rows');
  assert.deepEqual(rows(), before, 'the row nodes are kept');
  assert.equal(rows()[0].querySelector('.running-now-title'), titleNode);
  // A tick writes only the clock: nothing outside the counters line.
  [...timers.values()].forEach(fn => fn());
  const outside = observer.takeRecords().filter(r => {
    const node = r.target.nodeType === 3 ? r.target.parentNode : r.target;
    return !(node.closest && node.closest('.running-now-counters'));
  });
  assert.deepEqual(outside, []);
  observer.disconnect();
});

test('a finished run removes only its row; the last one hides the section and stops the clock', () => {
  const {c, document, list, rows, timers} = harness();
  const a = info('a', '/a', {started_at_ms: Date.now() - 9000}), b = info('b', '/x');
  c.syncHandleFrame({type: 'snapshot', runs: [a, b]});
  const keep = rows().find(r => r.dataset.sessionId === 'b');
  const observer = watch(c, list);
  c.syncHandleFrame({...a, type: 'run_finished'});
  const removed = observer.takeRecords().filter(r => r.type === 'childList' && r.target === list);
  assert.equal(removed.length, 1); assert.equal(removed[0].removedNodes.length, 1); assert.equal(removed[0].addedNodes.length, 0);
  assert.deepEqual(rows(), [keep]);
  c.syncHandleFrame({...info('c', '/c'), type: 'run_started'});
  const added = observer.takeRecords().filter(r => r.type === 'childList' && r.target === list);
  assert.equal(added.length, 1); assert.equal(added[0].addedNodes.length, 1);
  assert.equal(rows()[0], keep, 'existing row not re-created');
  c.syncHandleFrame({...b, type: 'run_finished'}); c.syncHandleFrame({...info('c', '/c'), type: 'run_finished'});
  assert.equal(document.querySelector('#running-now').hidden, true); assert.equal(timers.size, 0);
  observer.disconnect();
});

test('a run whose workers keep going stays as one row that turns into a workers row', () => {
  const {c, rows, text} = harness(); const a = info('a', '/a');
  c.syncHandleFrame({type: 'snapshot', runs: [a]});
  c.syncHandleFrame({type: 'background_agents', session_id: 'a', count: 2, project_path: '/a', project_name: 'Project A', title: 'Conversation a', started_at_ms: a.started_at_ms});
  const row = rows()[0];
  c.syncHandleFrame({...a, type: 'run_finished'});
  assert.deepEqual(rows(), [row]);
  assert.equal(text(row).status, '2 workers running');
  c.syncHandleFrame({type: 'background_agents', session_id: 'a', count: 0});
  assert.equal(rows().length, 0);
});

test('own client runs are listed; reconnect keeps the waiting state and original start', () => {
  const {c, rows, text} = harness(); const a = info('own', '/a', {client_id: 'this-client', state: 'waiting_answer'});
  c.syncHandleFrame({type: 'snapshot', runs: [a]});
  assert.equal(c.syncRuns.own.remote, undefined);
  assert.equal(text(rows()[0]).status, 'Waiting for an answer');
  const row = rows()[0];
  c.syncHandleFrame({type: 'snapshot', runs: [a]});
  assert.equal(c.syncRuns.own.started_at_ms, a.started_at_ms);
  assert.deepEqual(rows(), [row], 'a reconnect snapshot keeps the row');
});

test('opening a row switches project before resuming and does not attach on a failed switch', async () => {
  const {c, calls} = harness(); c.syncRuns.a = c.syncMakeRun(info('a', '/a'));
  c.projectAction = async (action, target) => { calls.push([action, target]); c.runningNowProjectPath = target; return true; };
  await c.openRunningNow('a');
  assert.deepEqual(calls, [['use', '/a'], ['resume', 'a']]);
  calls.length = 0; c.runningNowProjectPath = '/b'; c.projectAction = async () => false;
  await c.openRunningNow('a'); assert.deepEqual(calls, []);
  calls.length = 0; c.runningNowProjectPath = '/a';
  c.projectAction = async () => { throw new Error('no switch expected'); };
  await c.openRunningNow('a'); assert.deepEqual(calls, [['resume', 'a']], 'same project: no switch');
});

test('project switch return value signals success without changing existing detach path', async () => {
  const {c, calls} = harness();
  assert.equal(await c.projectAction('use', '/a'), true);
  assert.equal(calls[0][0], '/api/projects');
  assert.equal(calls[0][1].target, '/a');
  assert.ok(calls.some(call => call[0] === 'new'));
});

test('phone rows use ellipsis, full accessible titles and touch-sized rows', () => {
  const css = readSource(sourcePath(assets, 'phone.css'), 'utf8');
  assert.match(css, /\.running-now-item[^}]*min-width:0[^}]*min-height:44px/);
  assert.match(css, /\.running-now-item > span[^}]*text-overflow:ellipsis[^}]*white-space:nowrap/);
});
