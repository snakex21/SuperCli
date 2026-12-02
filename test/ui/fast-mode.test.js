import {assert, test, readSource, sourcePath, testDir, createSandbox, runScript} from './harness.js';
const source = readSource(sourcePath(testDir, '../../internal/webgui/assets/js/10-models.js'), 'utf8');

// Codex fast mode: a switch in the reasoning menu only for a model whose
// catalog offers it, a ⚡ badge in the toolbar while on, and a POST to
// /api/model/fast when clicked.
function harness() {
  function node(tag = 'div') {
    const n = {tag, children: [], events: {}, hidden: false, value: '', textContent: '', dataset: {}, attrs: {}, title: '',
      appendChild(child) { this.children.push(child); child.parent = this; return child; },
      addEventListener(name, fn) { this.events[name] = fn; },
      setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; }, removeAttribute() {}, focus() {}, contains() { return false; },
      closest(selector) {
        const m = /^button\[data-(\w+)\]$/.exec(selector);
        for (let x = this; x; x = x.parent) if (x.tag === 'button' && m && x.dataset[m[1]] !== undefined) return x;
        return null;
      },
      classList: {toggle() {}},
    };
    Object.defineProperty(n, 'innerHTML', {get() { return ''; }, set() { this.children = []; }});
    return n;
  }
  const nodes = new Map(), calls = [], toasts = [];
  const $ = selector => { if (!nodes.has(selector)) nodes.set(selector, node()); return nodes.get(selector); };
  $('#palette').hidden = true;
  $('#reasoning-menu').hidden = true;
  function el(tag, cls, text) { const n = node(tag); n.className = cls || ''; n.textContent = text || ''; return n; }
  let reply = {};
  const c = {$, $$: () => [], el, i18nEl: el, t: key => key, document: {addEventListener() {}}, ui: {lang: 'en'}, normalizeLanguage: x => x || '',
    activeModelID: 'gpt-x', activeProviderID: 'codex', activeSessionID: '', projectEpoch: 0,
    sessionRuntimeReady: Promise.resolve(), sessionByID: {},
    fmtTok: String, selectedModelID: String, modelDisplayName: String, saveBlobKey() {},
    toast: text => toasts.push(text), toastError: e => toasts.push(String(e)), localizeSystemText: String, checkHealth() {}, setTimeout() {},
    jpost: async (url, value) => { calls.push({url, value}); return reply; },
  };
  createSandbox(c); runScript(source, c);
  return {c, $, calls, toasts, setReply: r => { reply = r; }};
}
const flat = n => [n, ...n.children.flatMap(flat)];
const fastButton = $ => flat($('#reasoning-options')).find(n => n.tag === 'button' && n.dataset.fast !== undefined);

test('no fast switch and no badge for a model without the priority tier', () => {
  const {c, $} = harness();
  c.renderReasoning({configured: '', levels: ['low', 'high']});
  assert.equal(fastButton($), undefined);
  assert.equal($('#fast-badge').hidden, true);
});

test('a supported model shows the switch with the usage note; on shows the badge', () => {
  const {c, $} = harness();
  c.renderReasoning({configured: '', levels: ['low'], fast: {supported: true, on: false, description: '2x speed, increased usage'}});
  const button = fastButton($);
  assert.ok(button);
  assert.equal(button.dataset.fast, 'on');
  assert.equal(button.attrs['aria-checked'], 'false');
  const note = flat($('#reasoning-options')).find(n => n.textContent === 'model.fastNote');
  assert.ok(note, 'the note says it uses limits faster');
  assert.equal(note.title, '2x speed, increased usage');
  assert.equal($('#fast-badge').hidden, true);
  c.renderReasoning({configured: '', levels: ['low'], fast: {supported: true, on: true}});
  assert.equal(fastButton($).dataset.fast, 'off');
  assert.equal($('#fast-badge').hidden, false);
});

test('a Codex model without the priority tier shows a greyed "not available" line, no switch', () => {
  const {c, $} = harness();
  c.renderReasoning({configured: '', levels: ['low'], fast: {supported: false, on: false}});
  assert.equal(fastButton($), undefined);
  const nodes = flat($('#reasoning-options'));
  assert.ok(nodes.find(n => n.textContent === 'model.fastMode'), 'the section title stays');
  const line = nodes.find(n => n.textContent === 'model.fastUnavailable');
  assert.ok(line, 'the unavailable line is shown');
  assert.match(line.className, /fast-unavailable/);
  assert.equal(line.attrs['aria-disabled'], 'true');
  assert.equal($('#fast-badge').hidden, true);
});

test('the catalog speed multiplier is shown per model, and an unconfirmed tier says so', () => {
  const {c, $} = harness();
  c.t = key => key === 'model.fastSpeed' ? 'Szybkość {x}× · większe zużycie' : key;
  c.ui = {lang: 'pl'};
  c.renderReasoning({configured: '', levels: ['low'], fast: {supported: true, on: false, multiplier: 1.5, description: '1.5x speed, increased usage'}});
  let nodes = flat($('#reasoning-options'));
  assert.ok(nodes.find(n => /^Szybkość 1[,.]5× · większe zużycie$/.test(n.textContent)), nodes.map(n => n.textContent).join('|'));
  assert.ok(nodes.find(n => n.textContent === 'model.fastNote'));
  c.renderReasoning({configured: '', levels: ['low'], fast: {supported: true, on: false, unconfirmed: true}});
  nodes = flat($('#reasoning-options'));
  assert.ok(fastButton($), 'an unconfirmed tier still offers the switch');
  assert.ok(nodes.find(n => n.textContent === 'model.fastUnconfirmed'));
  assert.equal(nodes.find(n => /Szybkość/.test(n.textContent)), undefined, 'no multiplier when the catalog names none');
});

test('clicking the switch posts the new state and re-renders from the reply', async () => {
  const {c, $, calls, toasts, setReply} = harness();
  c.renderReasoning({configured: '', levels: ['low'], fast: {supported: true, on: false}});
  setReply({configured: '', levels: ['low'], fast: {supported: true, on: true}});
  await $('#reasoning-options').events.click({target: fastButton($)});
  assert.deepEqual(calls.map(x => [x.url, x.value.on]), [['/api/model/fast', true]]);
  assert.equal($('#fast-badge').hidden, false);
  assert.deepEqual(toasts, ['model.fastSavedOn']);
});

// A worker whose Codex model runs in fast mode shows ⚡ on its card label and
// names fast mode in the tooltip; a later run without it drops the marker.
const transcript = readSource(sourcePath(testDir, '../../internal/webgui/assets/js/04-transcript.js'), 'utf8');
test('worker card shows ⚡ while its model runs in fast mode', () => {
  function node(tag) { return {tag, children: [], title: '', textContent: '', parentNode: null,
    appendChild(n) { this.children.push(n); n.parentNode = this; return n; }}; }
  const w = {t: key => key, el: (tag, cls, text) => Object.assign(node(tag), {className: cls || '', textContent: text || ''})};
  createSandbox(w);
  runScript(transcript.slice(transcript.indexOf('function workerModelInfo'), transcript.indexOf('function addWorkerProgress')), w);
  const row = {_tname: node('span')};
  w.applyWorkerModelInfo(row, {model: 'gpt-x', reasoning_effort: 'none', fast: true});
  assert.equal(row._modelLabel.textContent, 'gpt-x ⚡');
  assert.ok(row.title.includes('model.fastOn'), row.title);
  // A restored notification without the flag keeps what the run reported.
  w.applyWorkerModelInfo(row, {model: 'gpt-x', reasoning_effort: 'none'});
  assert.equal(row._modelLabel.textContent, 'gpt-x ⚡');
  w.applyWorkerModelInfo(row, {model: 'gpt-x', reasoning_effort: 'none', fast: false});
  assert.equal(row._modelLabel.textContent, 'gpt-x');
  assert.equal(row.title, 'gpt-x');
});
