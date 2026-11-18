// The primary-model label renders once, on the accepted user row, from the typed settings the
// ingress already admitted. Assistant rows carry a stable role label and no model identity.
import assert from 'node:assert/strict';
import {after, test} from 'node:test';
import React from 'react';
import {renderToStaticMarkup} from 'react-dom/server';

const {sanitizeMessageAnnotations} = await import('./message-annotations.ts');
const {createServer} = await import('vite');
const {readFileSync} = await import('node:fs');
const server = await createServer({
  root: new URL('..', import.meta.url).pathname,
  server: {middlewareMode: true},
  appType: 'custom',
  logLevel: 'error',
});
const {TranscriptRow, primaryModelLabel} = await server.ssrLoadModule('/src/components/TranscriptRow.tsx');
const {AssistantIdentity} = await server.ssrLoadModule('/src/components/AssistantMessage.tsx');
after(async () => {
  delete globalThis.window;
  await server.close();
});

const text = html => html.replace(/<style[\s\S]*?<\/style>/g, '').replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ');
const render = element => {
  globalThis.window = {localStorage: {getItem: () => null, setItem() {}, removeItem() {}}};
  return text(renderToStaticMarkup(element));
};
const count = (html, needle) => html.split(needle).length - 1;
const wire = (extra = {}) => ({
  version: 1, scope: 'prepared_primary', provider: 'ollama', model: 'qwen3:30b-a3b',
  reasoning: {effort: 'high'}, ...extra,
});
const user = (settings, extra = {}) => sanitizeMessageAnnotations({
  id: 'session-user-o0', sender: 'user', text: 'q', timestamp: '3:00 PM',
  parts: [{type: 'text', text: 'q'}], ...(settings === undefined ? {} : {settings}), ...extra,
});
const row = message => render(React.createElement(TranscriptRow, {message}));

test('an accepted user row shows the primary pair and effort exactly once', () => {
  const html = row(user(wire()));
  assert.equal(count(html, 'Primary model:'), 1);
  assert.ok(html.includes('Primary model: ollama / qwen3:30b-a3b · high'));
});

test('a known effort of none is shown and an absent effort is not invented', () => {
  assert.ok(row(user(wire({reasoning: {effort: 'none'}}))).includes('ollama / qwen3:30b-a3b · none'));
  const html = row(user(wire({reasoning: undefined})));
  assert.ok(html.includes('Primary model: ollama / qwen3:30b-a3b'));
  assert.equal(html.includes('·'), false);
});

test('an attachment-only user row still shows the label', () => {
  const message = user(wire(), {text: '', parts: [{type: 'file', name: 'a.txt'}]});
  assert.equal(count(row(message), 'Primary model:'), 1);
});

test('legacy, optimistic, requested, half-pair and invalid-pair rows show no label', () => {
  for (const message of [
    user(undefined),
    user({version: 1, scope: 'requested', reasoning: {effort: 'high'}}),
    user(wire({model: undefined})),
    user(wire({provider: undefined})),
    user(wire({provider: 'http://evil'})),
    {id: 'pending-1', sender: 'user', text: 'q', timestamp: '', parts: [{type: 'text', text: 'q'}]},
  ]) {
    assert.equal(row(message).includes('Primary model'), false);
    assert.equal(primaryModelLabel(message), undefined);
  }
});

test('two saved inputs keep their own selections, whatever the pane now selects', () => {
  const a = user(wire({provider: 'p1', model: 'm1'}), {id: 'session-user-o0'});
  const b = user(wire({provider: 'p2', model: 'm2'}), {id: 'session-user-o2'});
  assert.ok(row(a).includes('p1 / m1') && !row(a).includes('p2'));
  assert.ok(row(b).includes('p2 / m2') && !row(b).includes('p1'));
});

test('assistant rows and the live identity carry a role label and no model identity', () => {
  const html = render(React.createElement(AssistantIdentity, {isRunning: true}));
  assert.ok(html.includes('Assistant'));
  assert.equal(/provider_name|model_id|Primary model/.test(html), false);
  const settingsOnAssistant = {id: 'a1', sender: 'assistant', text: 'x', timestamp: '', parts: [{type: 'text', text: 'x'}], status: 'complete', settings: wire()};
  assert.equal(row(settingsOnAssistant).includes('Primary model'), false);
  assert.equal(row(sanitizeMessageAnnotations(settingsOnAssistant)).includes('ollama'), false);
});

test('the obsolete model/effort props are gone from the render chain', () => {
  const read = name => readFileSync(new URL(`./components/${name}`, import.meta.url), 'utf8');
  assert.doesNotMatch(read('AssistantMessage.tsx'), /effort|model\?:/);
  assert.doesNotMatch(read('TranscriptRow.tsx'), /previous\.(model|effort)/);
  assert.doesNotMatch(read('ViewPane.tsx'), /effort=\{effort\}|model=\{session\?\.model\}/);
});
