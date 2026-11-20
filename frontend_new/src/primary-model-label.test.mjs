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
  assert.doesNotMatch(props, /provider|model=|effortLabel|settings/);
});

test('a canonical user row renders the label with an explicit user role', () => {
  const message = user(wire());
  assert.equal(message.sender, 'user');
  assert.equal(count(row(message), 'Primary model:'), 1);
});

test('assistant identity shows the turn\'s recorded provider, model and effort, and Jad otherwise', () => {
  const attributed = render(React.createElement(AssistantIdentity, {
    isRunning: true, attribution: {provider: 'ollama', model: 'qwen3:30b-a3b', effort: 'high'},
  }));
  assert.ok(attributed.includes('ollama') && attributed.includes('qwen3:30b-a3b') && attributed.includes('high'));
  assert.equal(/provider_name|model_id|Assistant|Astra/.test(attributed), false);
  const noEffort = render(React.createElement(AssistantIdentity, {attribution: {provider: 'p', model: 'm'}}));
  assert.ok(noEffort.includes('p') && noEffort.includes('m'));
  for (const html of [
    render(React.createElement(AssistantIdentity, {isRunning: true})),
    render(React.createElement(AssistantIdentity, {})),
  ]) {
    assert.ok(html.includes('Jad'));
    assert.equal(/provider_name|model_id|Primary model|Assistant|Astra/.test(html), false);
  }
});

test('assistant rows take the model only from the supplied attribution, never from their own settings', () => {
  const settingsOnAssistant = {id: 'a1', sender: 'assistant', text: 'x', timestamp: '', parts: [{type: 'text', text: 'x'}], status: 'complete', settings: wire()};
  assert.equal(row(settingsOnAssistant).includes('Primary model'), false);
  assert.equal(row(sanitizeMessageAnnotations(settingsOnAssistant)).includes('ollama'), false);
  assert.ok(row(settingsOnAssistant, {provider: 'prov-x', model: 'model-y', effort: 'low'}).includes('prov-x'));
  assert.ok(row(settingsOnAssistant).includes('Jad'));
});

test('the render chain carries only the per-turn attribution, never the pane next-run choice', () => {
  const read = name => readFileSync(new URL(`./components/${name}`, import.meta.url), 'utf8');
  assert.doesNotMatch(read('AssistantMessage.tsx'), /effort\?:|model\?:|Astra|provider_name|model_id/);
  assert.doesNotMatch(read('TranscriptRow.tsx'), /previous\.(model|effort)\b/);
  assert.doesNotMatch(read('ViewPane.tsx'), /effort=\{effort\}|model=\{session\?\.model\}|Astra/);
  const props = read('ViewPane.tsx').match(/<TranscriptRow[\s\S]*?\/>/)[0];
  assert.match(props, /assistantAttribution=\{assistantModels\.get\(message\.id\)\}/);
  assert.doesNotMatch(props, /provider=|model=|effortLabel|settings=/);
  assert.match(read('ViewPane.tsx'), /<AssistantIdentity isRunning=\{isStreaming\} attribution=\{liveModel\} \/>/);
});

test('the row memo compares every field of the assistant attribution', () => {
  const source = readFileSync(new URL('./components/TranscriptRow.tsx', import.meta.url), 'utf8');
  for (const field of ['provider', 'model', 'effort']) {
    assert.ok(source.includes(`previous.assistantAttribution?.${field} === next.assistantAttribution?.${field}`), field);
  }
});
