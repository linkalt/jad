// The primary model of an accepted user row is exposed only through the avatar tooltip's display rows (the
// bubble prints no label). Assistant rows show only their own turn's attribution.
import assert from 'node:assert/strict';
import {after, test} from 'node:test';
import React from 'react';

const {sanitizeMessageAnnotations} = await import('./message-annotations.ts');
const {readFileSync} = await import('node:fs');
const {historyDisplay} = await import('./message-history-display.ts');
const {loadTranscriptRowRenderer} = await import('./transcript-row-render.mjs');
const renderer = await loadTranscriptRowRenderer();
const {AssistantIdentity, renderText: render, renderRow: row} = renderer;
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

const shown = message => Object.fromEntries(historyDisplay(message).rows.map(r => [r.label, r.value]));

test('an accepted user row exposes the primary pair and effort in its tooltip rows, and prints no label in the bubble', () => {
  const message = user(wire());
  assert.deepEqual(shown(message), {Mode: 'not recorded', 'Reasoning effort': 'high', Origin: 'not recorded', Provider: 'ollama', Model: 'qwen3:30b-a3b'});
  const html = row(message);
  assert.equal(html.includes('Primary model'), false);
  assert.equal(html.includes('Details'), false);
  assert.equal(html.includes('qwen3:30b-a3b'), false, 'the bubble itself carries no model text; it lives in the tooltip');
});

test('a known effort of none is exposed and an absent effort is not invented', () => {
  assert.equal(shown(user(wire({reasoning: {effort: 'none'}})))['Reasoning effort'], 'none');
  assert.equal(shown(user(wire({reasoning: undefined})))['Reasoning effort'], 'not recorded');
});

test('an attachment-only user row renders its attachment without a label', () => {
  const message = user(wire(), {text: '[file: a.pdf]', parts: [{type: 'text', text: '[file: a.pdf]', files: ['a.pdf']}]});
  const html = row(message);
  assert.ok(html.includes('a.pdf'), 'the attachment is rendered');
  assert.equal(html.includes('Primary model'), false);
  assert.equal(shown(message).Provider, 'ollama');
});

test('legacy, optimistic, requested, half-pair and invalid-pair rows record no provider or model', () => {
  for (const message of [
    user(undefined),
    user({version: 1, scope: 'requested', reasoning: {effort: 'high'}, provider: 'ollama', model: 'm'}),
    user(wire({model: undefined})),
    user(wire({provider: undefined})),
    user(wire({provider: 'http://evil'})),
    {id: 'pending-1', sender: 'user', text: 'q', timestamp: '', parts: [{type: 'text', text: 'q'}]},
  ]) {
    assert.equal(row(message).includes('Primary model'), false);
    assert.equal(shown(message).Provider, 'not recorded');
    assert.equal(shown(message).Model, 'not recorded');
  }
});

test('rows keep their own recorded selections; the row takes only the message, never a pane selection', () => {
  const a = user(wire({provider: 'p1', model: 'm1'}), {id: 'session-user-o0'});
  const b = user(wire({provider: 'p2', model: 'm2'}), {id: 'session-user-o2'});
  assert.deepEqual([shown(a).Provider, shown(a).Model], ['p1', 'm1']);
  assert.deepEqual([shown(b).Provider, shown(b).Model], ['p2', 'm2']);
  // The only input is the message: the pane's current selection feeds the title/drawer, not the row.
  const read = name => readFileSync(new URL(`./components/${name}`, import.meta.url), 'utf8');
  const props = read('ViewPane.tsx').match(/<TranscriptRow[\s\S]*?\/>/)[0];
  assert.match(props, /message=\{message\}/);
  assert.doesNotMatch(props, /provider|model=|effortLabel|settings/);
});

test('a canonical user row has an explicit user role and renders the avatar without a label', () => {
  const message = user(wire());
  assert.equal(message.sender, 'user');
  assert.equal(count(row(message), 'Primary model:'), 0);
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
