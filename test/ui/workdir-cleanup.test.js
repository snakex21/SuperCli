import {assert, test, readSource, sourcePath, testDir, createSandbox, runScript} from './harness.js';
const assets = sourcePath(testDir, '../../internal/webgui/assets');
const read = file => readSource(sourcePath(assets, file), 'utf8');
const catalog = JSON.parse(read('locales/en.json'));
function node(tag, cls, text) {
  return { tag, className: cls || '', textContent: text || '', title: '', disabled: false, children: [], events: {}, attrs: {}, dataset: {},
    classList: {set: new Set(), add(c) {this.set.add(c);}, remove(c) {this.set.delete(c);}, toggle() {}, contains(c) {return this.set.has(c);}},
    appendChild(n) {this.children.push(n); return n;}, addEventListener(type, fn) {this.events[type] = fn;}, setAttribute(k, v) {this.attrs[k] = v;},
  };
}
function harness(preview, clean) {
  const calls = [];
  const w = {sections: {}, el: node, t: key => catalog[key] || key,
    i18nEl: (tag, cls, key) => node(tag, cls, catalog[key] || key),
    tn: (key, n, shown) => key + ':' + shown, tnv: (key, n, vars, shown) => key + ':' + shown + ':' + vars.size,
    fmtSize: b => b + ' B', fmtInteger: n => String(n),
    j: async url => {calls.push(['GET', url]); return preview;},
    jpost: async url => {calls.push(['POST', url]); if (clean instanceof Error) throw clean; return clean;},
    toast() {},
  };
  createSandbox(w); runScript(read('js/11b-panel-settings.js'), w);
  const row = w.workdirCleanRow();
  return {row, button: row.children[0], note: row.children[1], calls};
}

test('Clean now previews first, then deletes on the second click, updating in place', async () => {
  const h = harness({entries: [{path: 'a'}, {path: 'b'}], total_bytes: 2048}, {removed: 2, freed_bytes: 2048, errors: 0});
  assert.equal(h.button.textContent, 'Clean now');
  await h.button.events.click();
  assert.deepEqual(h.calls, [['GET', '/api/housekeeping/workdirs']], 'first click is only a dry run');
  assert.equal(h.note.textContent, 'set.workdirs.preview:2:2048 B');
  assert.equal(h.button.textContent, catalog['set.workdirs.confirm']);
  await h.button.events.click();
  assert.deepEqual(h.calls[1], ['POST', '/api/housekeeping/workdirs']);
  assert.equal(h.note.textContent, 'set.workdirs.done:2:2048 B');
  assert.equal(h.button.textContent, 'Clean now');
  assert.equal(h.button.disabled, false);
});

test('Clean now with nothing to clean never posts; a busy refusal is explained', async () => {
  const empty = harness({entries: [], total_bytes: 0}, null);
  await empty.button.events.click(); await empty.button.events.click();
  assert.ok(empty.calls.every(c => c[0] === 'GET'));
  assert.equal(empty.note.textContent, catalog['set.workdirs.nothing']);
  const busy = harness({entries: [{path: 'a'}], total_bytes: 1}, new Error('{"busy":true}'));
  await busy.button.events.click(); await busy.button.events.click();
  assert.equal(busy.note.textContent, catalog['set.workdirs.busy']);
});
