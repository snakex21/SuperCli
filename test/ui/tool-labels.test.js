import {assert, test, readSource, sourcePath, testDir, createSandbox, runScript, parseHTML} from './harness.js';

// Visual QA: command_monitor showed its raw name, no glyph or colour, and a
// check-in showed only its pattern. Tool rows read as label, kind and a
// summary of what the call does.
const assets = sourcePath(testDir, '../../internal/webgui/assets');
const english = JSON.parse(readSource(sourcePath(assets, 'locales/en.json'), 'utf8'));
const polish = JSON.parse(readSource(sourcePath(assets, 'locales/pl.json'), 'utf8'));

function harness(catalog) {
  const {document} = parseHTML('<!doctype html><html><body></body></html>');
  const c = createSandbox({document, Object, JSON, String, Number, Math, Array,
    window: document.defaultView, localStorage: {getItem: () => null},
    $: () => document.createElement('div'), $$: () => [],
    el(tag, cls, text) { const n = document.createElement(tag); n.className = cls || ''; if (text != null) n.textContent = text; return n; },
    t: key => catalog[key] || english[key] || key,
    clip: (value, n) => String(value).length > n ? String(value).slice(0, n - 1) + '…' : String(value),
    superCliUI: {fileMutationTools: {write_file: true}, mutationKind: () => ''},
  });
  runScript(readSource(sourcePath(assets, 'js/04-transcript.js'), 'utf8'), c);
  return c;
}

test('command_monitor reads as its action, command and check-in condition', () => {
  const c = harness(english);
  assert.equal(c.toolHint('command_monitor', '{"action":"list"}').name, 'Background commands');
  assert.equal(c.toolHint('command_monitor', '{"action":"list"}').hint, 'running commands');
  assert.equal(c.toolHint('command_monitor', '{"action":"watch","id":"bgcmd-3-aa","after_minutes":5,"pattern":"FAIL|error:"}').hint,
    'check-in · bgcmd-3-aa · in 5 min or when output matches /FAIL|error:/');
  c.noteBackgroundCommands('<background-command>\n<id>bgcmd-3-aa</id>\n<status>running</status>\n<command>go test ./...</command>\n<runtime>2m</runtime>\n</background-command>');
  assert.equal(c.toolHint('command_monitor', '{"action":"watch","id":"bgcmd-3-aa","pattern":"FAIL"}').hint,
    'check-in · $ go test ./... · when output matches /FAIL/');
  c.noteBackgroundCommandList([{id: 'bgcmd-4-bb', command: 'npm run build'}]);
  assert.equal(c.toolHint('command_monitor', '{"action":"kill","id":"bgcmd-4-bb"}').hint, 'stop · $ npm run build');
  const pl = harness(polish);
  assert.equal(pl.toolHint('command_monitor', '{"action":"load"}').name, 'Polecenia w tle');
  assert.equal(pl.toolHint('command_monitor', '{"action":"load"}').hint, 'obciążenie komputera');
});

test('every tool has a kind; summaries lead with the action', () => {
  const c = harness(polish);
  assert.equal(c.toolKind('command_monitor'), 'run');
  assert.equal(c.toolKind('scratchpad'), 'plan');
  assert.equal(c.toolKind('task'), 'agent');
  assert.equal(c.toolKind('generate_image'), 'media');
  assert.equal(c.toolKind('some_mcp_tool'), '');
  assert.equal(c.toolHint('scratchpad', '{"action":"write","name":"plan","text":"krok 1"}').name, 'Notatki robocze');
  assert.equal(c.toolHint('browser', '{"action":"open","url":"https://example.test"}').hint, 'open · https://example.test');
  assert.equal(c.toolHint('worker_auto_resume', '{"enable":false}').hint, 'wyłączenie');
  assert.equal(c.toolHint('invoke_tool', '{"tool":"read_lines","args":{"file":"a.go"}}').hint, 'Odczyt pliku · a.go');
  const row = c.el('details', 'tool-row');
  c.applyToolKind(row, 'darwin');
  assert.ok(row.classList.contains('tk-agent'));
  c.applyToolKind(row, 'read_lines');
  assert.ok(row.classList.contains('tk-read') && !row.classList.contains('tk-agent'));
});
