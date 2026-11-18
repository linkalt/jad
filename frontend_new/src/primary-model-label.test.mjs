// The primary-model label renders once, on the accepted user row, from the typed settings the
// ingress already admitted. Assistant rows carry a stable role label and no model identity.
import assert from 'node:assert/strict';
import {after, test} from 'node:test';
import React from 'react';

const {sanitizeMessageAnnotations} = await import('./message-annotations.ts');
const {readFileSync} = await import('node:fs');
const {loadTranscriptRowRenderer} = await import('./transcript-row-render.mjs');
const renderer = await loadTranscriptRowRenderer();
const {primaryModelLabel, AssistantIdentity, renderText: render, renderRow: row} = renderer;
after(() => renderer.close());

const count = (html, needle) => html.split(needle).length - 1;
const wire = (extra = {}) => ({
  version: 1, scope: 'prepared_primary', provider: 'ollama', model: 'qwen3:30b-a3b',
  reasoning: {effort: 'high'}, ...extra,
});
const user = (settings, extra = {}) => sanitizeMessageAnnotations({
  id: 'session-user-o0', sender: 'user', text: 'q', timestamp: '3:00 PM',
  parts: [{type: 'text', text: 'q'}], ...(settings === undefined ? {} : {settings}), ...extra,
});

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
  const message = user(wire(), {text: '[file: a.pdf]', parts: [{type: 'text', text: '[file: a.pdf]', files: ['a.pdf']}]});
  const html = row(message);
  assert.ok(html.includes('a.pdf'), 'the attachment is rendered');
  assert.equal(count(html, 'Primary model:'), 1);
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

test('rows keep their own recorded selections; the row takes only the message, never a pane selection', () => {
  const a = user(wire({provider: 'p1', model: 'm1'}), {id: 'session-user-o0'});
  const b = user(wire({provider: 'p2', model: 'm2'}), {id: 'session-user-o2'});
  assert.ok(row(a).includes('p1 / m1') && !row(a).includes('p2'));
  assert.ok(row(b).includes('p2 / m2') && !row(b).includes('p1'));
  // The only input is the message: the pane's current selection feeds the title/drawer, not the row.
  const read = name => readFileSync(new URL(`./components/${name}`, import.meta.url), 'utf8');
  const props = read('ViewPane.tsx').match(/<TranscriptRow[\s\S]*?\/>/)[0];
  assert.match(props, /message=\{message\}/);
  assert.doesNotMatch(props, /provider|model|effort|settings/);
});

test('a canonical user row renders the label with an explicit user role', () => {
  const message = user(wire());
  assert.equal(message.sender, 'user');
  assert.equal(count(row(message), 'Primary model:'), 1);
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
