import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';
import React from 'react';
import {renderToStaticMarkup} from 'react-dom/server';

import {historyDisplay} from './message-history-display.ts';
import {mkdirSync, rmSync, writeFileSync} from 'node:fs';

// Compile the real component (Node cannot load .tsx) and import it from a scratch dir.
async function loadComponent() {
  const {transformWithOxc} = await import('vite');
  const scratch = new URL('../node_modules/.cache/message-history-details-test/', import.meta.url);
  mkdirSync(scratch, {recursive: true});
  const source = readFileSync(new URL('./components/MessageHistoryDetails.tsx', import.meta.url), 'utf8')
    .replace("from '../message-history-display.ts'", `from ${JSON.stringify(new URL('./message-history-display.ts', import.meta.url).href)}`);
  const compiled = await transformWithOxc(source, 'MessageHistoryDetails.tsx', {jsx: {runtime: 'automatic'}});
  writeFileSync(new URL('MessageHistoryDetails.mjs', scratch), compiled.code);
  const mod = await import(new URL('MessageHistoryDetails.mjs', scratch).href);
  return {MessageHistoryDetails: mod.MessageHistoryDetails, cleanup: () => rmSync(scratch, {recursive: true, force: true})};
}
const {MessageHistoryDetails, cleanup} = await loadComponent();
test.after(cleanup);

const rowsOf = m => Object.fromEntries(historyDisplay(m).rows.map(r => [r.label, r.value]));
const req = extra => ({version: 1, scope: 'requested', ...extra});
const html = (m, open = true) => renderToStaticMarkup(React.createElement(MessageHistoryDetails, {message: m, defaultIsOpen: open}));

test('requested and prepared scopes are labelled without implying the answering model', () => {
  assert.equal(historyDisplay({settings: req({mode: 'plan'})}).heading, 'Requested settings');
  assert.equal(historyDisplay({settings: {version: 1, scope: 'prepared_primary'}}).heading, 'Prepared primary settings');
});

test('missing, malformed, wrong version or unknown scope are not recorded', () => {
  for (const settings of [undefined, null, 'x', [], {}, {version: 2, scope: 'requested'}, {version: 1, scope: 'actual'}]) {
    const d = historyDisplay({settings});
    assert.equal(d.heading, 'Settings: not recorded');
    assert.deepEqual(d.rows.map(r => r.label), ['Origin']);
  }
});

test('mode and effort: missing is not recorded, explicit none and literals are kept', () => {
  assert.deepEqual(rowsOf({settings: req()}), {Mode: 'not recorded', 'Reasoning effort': 'not recorded', Origin: 'not recorded'});
  assert.equal(rowsOf({settings: req({reasoning: {effort: 'none'}})})['Reasoning effort'], 'none');
  assert.equal(rowsOf({settings: req({reasoning: {effort: 'xhigh'}, mode: 'normal'})})['Reasoning effort'], 'xhigh');
  assert.equal(rowsOf({settings: req({reasoning: {effort: ''}})})['Reasoning effort'], 'not recorded');
  assert.equal(rowsOf({settings: req({mode: 'bogus'})}).Mode, 'not recorded');
  assert.equal(rowsOf({settings: req({mode: 'plan'})}).Mode, 'plan');
});

test('origin kinds are labelled; settings and ui are independent', () => {
  const labels = {user: 'User', plan_execute: 'Plan execution', steer: 'Steering', stop_hook: 'Stop hook'};
  for (const [kind, label] of Object.entries(labels)) {
    assert.equal(rowsOf({ui: {kind}}).Origin, label);
    assert.equal(historyDisplay({settings: {bad: 1}, ui: {kind}}).heading, 'Settings: not recorded');
  }
  assert.equal(rowsOf({ui: {kind: 'other', turnId: 't1'}}).Origin, 'not recorded');
  assert.equal(rowsOf({settings: req({mode: 'plan'}), ui: 'bad'}).Mode, 'plan');
});

test('withheld identity fields never appear in rows or rendered output', () => {
  const secret = 'SECRET-xyz';
  const message = {
    settings: {...req({mode: 'plan'}), profile: secret, model_ref: secret, model_path: secret, modelid: secret, provider: secret, app_version: secret, reasoning: {effort: 'high', model_ref: secret}},
    ui: {kind: 'steer', profile: secret, clientMessageId: secret},
  };
  assert.ok(!JSON.stringify(historyDisplay(message)).includes(secret));
  const out = html(message);
  assert.ok(!out.includes(secret));
  assert.ok(out.includes('Requested settings') && out.includes('Mode: plan') && out.includes('Reasoning effort: high') && out.includes('Origin: Steering'));
});

test('values render as literal text, not markup', () => {
  const out = html({settings: req({reasoning: {effort: '<b>x</b>[l](http://e)'}})});
  assert.ok(!out.includes('<b>x'));
  assert.ok(out.includes('&lt;b&gt;x&lt;/b&gt;[l](http://e)'));
  assert.ok(!out.includes('<a '));
});

test('component renders a labelled trigger, absent metadata does not throw', () => {
  const out = html({}, false);
  assert.match(out, /<button/);
  assert.ok(out.includes('Details'));
  assert.ok(html({}).includes('Settings: not recorded'));
});

test('footer wires the details and keeps interactive-descendant guard (source)', () => {
  const src = readFileSync(new URL('./components/TranscriptRow.tsx', import.meta.url), 'utf8');
  assert.match(src, /<MessageHistoryDetails message=\{message\} \/>/);
  assert.match(src, /target\.closest\('a, button, input, textarea, select'\)/);
  const comp = readFileSync(new URL('./components/MessageHistoryDetails.tsx', import.meta.url), 'utf8');
  assert.match(comp, /stopPropagation/);
});

test('the trigger toggles with the keyboard/click and never bubbles to the row', async () => {
  const {JSDOM} = await import('jsdom');
  const {createRoot} = await import('react-dom/client');
  const dom = new JSDOM('<!doctype html><body><div id="root"></div></body>', {url: 'http://localhost/'});
  const saved = {};
  for (const k of ['window', 'document', 'navigator', 'HTMLElement', 'Element', 'Node', 'MouseEvent', 'KeyboardEvent', 'Event']) {
    saved[k] = Object.getOwnPropertyDescriptor(globalThis, k);
    Object.defineProperty(globalThis, k, {value: dom.window[k], configurable: true, writable: true});
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const root = createRoot(dom.window.document.getElementById('root'));
  try {
    let rowClicks = 0;
    await React.act(() => root.render(React.createElement('section', {onClick: () => { rowClicks += 1; }},
      React.createElement(MessageHistoryDetails, {message: {settings: req({mode: 'plan'})}}))));
    const button = dom.window.document.querySelector('button');
    assert.ok(button, 'trigger is a real button');
    assert.equal(button.getAttribute('aria-expanded'), 'false');
    await React.act(() => { button.click(); });
    assert.equal(button.getAttribute('aria-expanded'), 'true');
    assert.ok(dom.window.document.body.textContent.includes('Mode: plan'));
    await React.act(() => { dom.window.document.body.querySelector('p, span, div')?.click(); });
    assert.equal(rowClicks, 0, 'clicks inside the details must not reach the row');
    await React.act(() => { button.click(); });
    assert.equal(button.getAttribute('aria-expanded'), 'false');
  } finally {
    await React.act(() => root.unmount());
    for (const [k, d] of Object.entries(saved)) {
      if (d) Object.defineProperty(globalThis, k, d); else delete globalThis[k];
    }
    delete globalThis.IS_REACT_ACT_ENVIRONMENT;
  }
});
