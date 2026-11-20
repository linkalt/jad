import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';
import React from 'react';

import {historyDisplay} from './message-history-display.ts';
import {mkdirSync, rmSync, writeFileSync} from 'node:fs';

// Compile the real component (Node cannot load .tsx) and import it from a scratch dir.
async function loadComponent() {
  const {transformWithOxc} = await import('vite');
  const scratch = new URL('../node_modules/.cache/user-message-avatar-test/', import.meta.url);
  mkdirSync(scratch, {recursive: true});
  const source = readFileSync(new URL('./components/UserMessageAvatar.tsx', import.meta.url), 'utf8')
    .replace("from '../message-history-display.ts'", `from ${JSON.stringify(new URL('./message-history-display.ts', import.meta.url).href)}`);
  const compiled = await transformWithOxc(source, 'UserMessageAvatar.tsx', {jsx: {runtime: 'automatic'}});
  writeFileSync(new URL('UserMessageAvatar.mjs', scratch), compiled.code);
  const mod = await import(new URL('UserMessageAvatar.mjs', scratch).href);
  return {UserMessageAvatar: mod.UserMessageAvatar, cleanup: () => rmSync(scratch, {recursive: true, force: true})};
}
const {UserMessageAvatar, cleanup} = await loadComponent();
test.after(cleanup);

const rowsOf = m => Object.fromEntries(historyDisplay(m).rows.map(r => [r.label, r.value]));
const req = extra => ({version: 1, scope: 'requested', ...extra});

test('requested and prepared scopes are labelled without implying the answering model', () => {
  assert.equal(historyDisplay({settings: req({mode: 'plan'})}).heading, 'Requested settings');
  assert.equal(historyDisplay({settings: {version: 1, scope: 'prepared_primary'}}).heading, 'Prepared primary settings');
});

const ALL5 = ['Mode', 'Reasoning effort', 'Origin', 'Provider', 'Model'];
const NR = 'not recorded';
const prim = extra => ({version: 1, scope: 'prepared_primary', provider: 'ollama', model: 'qwen3:30b-a3b', ...extra});

test('missing, malformed, wrong version or unknown scope are all not recorded, with the five rows in order', () => {
  for (const settings of [undefined, null, 'x', [], {}, {version: 2, scope: 'requested'}, {version: 1, scope: 'actual'}]) {
    const d = historyDisplay({settings});
    assert.equal(d.heading, 'Settings: not recorded');
    assert.deepEqual(d.rows.map(r => r.label), ALL5);
    assert.ok(d.rows.every(r => r.value === NR));
  }
});

test('a valid prepared_primary row shows all five fields in order', () => {
  const d = historyDisplay({settings: prim({mode: 'plan', reasoning: {effort: 'high'}}), ui: {kind: 'steer'}});
  assert.equal(d.heading, 'Prepared primary settings');
  assert.deepEqual(d.rows.map(r => `${r.label}: ${r.value}`), [
    'Mode: plan', 'Reasoning effort: high', 'Origin: Steering', 'Provider: ollama', 'Model: qwen3:30b-a3b',
  ]);
});

test('provider and model are only the validated prepared_primary pair, never requested, half or invalid', () => {
  for (const settings of [
    req({provider: 'ollama', model: 'm', mode: 'plan'}),
    prim({model: undefined}),
    prim({provider: undefined}),
    prim({provider: 'http://evil'}),
    prim({model: '../etc/passwd'}),
    {version: 1, scope: 'prepared_primary'},
  ]) {
    const r = rowsOf({settings});
    assert.equal(r.Provider, NR, JSON.stringify(settings));
    assert.equal(r.Model, NR, JSON.stringify(settings));
  }
  assert.equal(rowsOf({settings: req({mode: 'plan'})}).Mode, 'plan', 'requested mode is still shown');
});

test('mode and effort: missing is not recorded, explicit none and literals are kept', () => {
  assert.deepEqual(rowsOf({settings: req()}), {Mode: NR, 'Reasoning effort': NR, Origin: NR, Provider: NR, Model: NR});
  assert.equal(rowsOf({settings: req({reasoning: {effort: 'none'}})})['Reasoning effort'], 'none');
  assert.equal(rowsOf({settings: req({reasoning: {effort: 'xhigh'}, mode: 'normal'})})['Reasoning effort'], 'xhigh');
  assert.equal(rowsOf({settings: req({reasoning: {effort: ''}})})['Reasoning effort'], NR);
  assert.equal(rowsOf({settings: req({mode: 'bogus'})}).Mode, NR);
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

const DOM_GLOBALS = ['window', 'document', 'navigator', 'HTMLElement', 'HTMLButtonElement', 'HTMLInputElement', 'Element', 'Node', 'MouseEvent', 'KeyboardEvent', 'Event'];

async function withDom(message, body) {
  const {JSDOM} = await import('jsdom');
  const {createRoot} = await import('react-dom/client');
  const dom = new JSDOM('<!doctype html><body><div id="root"></div></body>', {url: 'http://localhost/'});
  const saved = {};
  for (const k of DOM_GLOBALS) {
    saved[k] = Object.getOwnPropertyDescriptor(globalThis, k);
    Object.defineProperty(globalThis, k, {value: dom.window[k], configurable: true, writable: true});
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const root = createRoot(dom.window.document.getElementById('root'));
  const selections = [];
  const Row = () => React.createElement('section', {
    'data-testid': 'row',
    tabIndex: 0,
    onClick: event => {
      const target = event.target;
      if (target instanceof Element && target.closest('a, button, input, textarea, select')) return;
      if (window.getSelection()?.toString()) return;
      selections.push('click');
    },
    onKeyDown: event => {
      if (event.target !== event.currentTarget || (event.key !== 'Enter' && event.key !== ' ')) return;
      event.preventDefault();
      selections.push('key');
    },
  },
  React.createElement('p', {id: 'row-text'}, 'message body outside the avatar'),
  React.createElement(UserMessageAvatar, {message}));
  const doc = dom.window.document;
  const ctx = {
    dom, doc, selections,
    row: () => doc.querySelector('[data-testid="row"]'),
    trigger: () => doc.querySelector('[tabindex="0"]:not([data-testid])'),
    tooltip: () => doc.querySelector('[role="tooltip"]'),
    tipText: () => doc.body.textContent,
    act: fn => React.act(fn),
    key: (target, key) => {
      const ev = new dom.window.KeyboardEvent('keydown', {key, bubbles: true, cancelable: true});
      target.dispatchEvent(ev);
      return ev;
    },
  };
  try {
    await React.act(() => root.render(React.createElement(Row)));
    await body(ctx);
  } finally {
    await React.act(() => root.unmount());
    for (const [k, d] of Object.entries(saved)) {
      if (d) Object.defineProperty(globalThis, k, d); else delete globalThis[k];
    }
    delete globalThis.IS_REACT_ACT_ENVIRONMENT;
  }
}

const PRIMARY = {settings: prim({mode: 'plan', reasoning: {effort: 'high'}}), ui: {kind: 'steer'}};
const FIVE = ['Mode: plan', 'Reasoning effort: high', 'Origin: Steering', 'Provider: ollama', 'Model: qwen3:30b-a3b'];

const lines = tip => [...tip.querySelectorAll('span')].map(el => el.textContent).filter(t => t.includes(': '));
const settle = async c => { await new Promise(r => setTimeout(r, 350)); await c.act(() => {}); };

test('DOM: the avatar is a focusable trigger and focusing it shows all five fields in the tooltip', async () => {
  await withDom(PRIMARY, async c => {
    const t = c.trigger();
    assert.ok(t, 'trigger exists');
    assert.equal(t.tabIndex, 0);
    assert.ok(t.querySelector('[role="img"]'), 'the avatar is inside the trigger');
    await c.act(() => { t.focus(); });
    await settle(c);
    assert.equal(c.doc.activeElement, t);
    const tip = c.tooltip();
    assert.ok(tip, 'tooltip rendered on focus');
    assert.equal(t.getAttribute('aria-describedby'), tip.id, 'trigger is described by the tooltip');
    assert.deepEqual(lines(tip), FIVE);
  });
});

test('DOM: hovering the avatar shows the same five fields', async () => {
  await withDom(PRIMARY, async c => {
    await c.act(() => { c.trigger().dispatchEvent(new c.dom.window.MouseEvent('mouseover', {bubbles: true})); c.trigger().dispatchEvent(new c.dom.window.MouseEvent('mouseenter')); });
    await settle(c);
    assert.deepEqual(lines(c.tooltip()), FIVE);
  });
});

test('DOM: an unrecorded message shows five not-recorded rows without throwing', async () => {
  await withDom({}, async c => {
    await c.act(() => { c.trigger().focus(); });
    await settle(c);
    assert.deepEqual(lines(c.tooltip()), ALL5.map(l => `${l}: ${NR}`));
  });
});

test('DOM: withheld identity fields and non-prepared provider/model never reach the tooltip', async () => {
  const secret = 'SECRET-xyz';
  const message = {
    settings: {...req({mode: 'plan'}), profile: secret, model_ref: secret, model_path: secret, modelid: secret, provider: secret, model: secret, app_version: secret, reasoning: {effort: 'high', model_ref: secret}},
    ui: {kind: 'steer', profile: secret, clientMessageId: secret},
  };
  assert.ok(!JSON.stringify(historyDisplay(message)).includes(secret));
  await withDom(message, async c => {
    await c.act(() => { c.trigger().focus(); });
    await settle(c);
    assert.ok(!c.doc.body.innerHTML.includes(secret));
    assert.deepEqual(lines(c.tooltip()), ['Mode: plan', 'Reasoning effort: high', 'Origin: Steering', `Provider: ${NR}`, `Model: ${NR}`]);
  });
});

test('DOM: values render as literal text, not markup', async () => {
  await withDom({settings: req({reasoning: {effort: '<b>x</b>[l](http://e)'}})}, async c => {
    await c.act(() => { c.trigger().focus(); });
    await settle(c);
    const tip = c.tooltip();
    assert.ok(!tip.querySelector('b') && !tip.querySelector('a'));
    assert.ok(lines(tip).includes('Reasoning effort: <b>x</b>[l](http://e)'));
  });
});

test('DOM: clicks and keys on the avatar do not select the row (isolation)', async () => {
  await withDom(PRIMARY, async c => {
    await c.act(() => { c.trigger().click(); });
    await c.act(() => { c.trigger().querySelector('[role="img"]').click(); });
    for (const key of ['Enter', ' ']) {
      c.key(c.trigger(), key);
    }
    assert.deepEqual(c.selections, [], 'avatar interaction never selects the row');
  });
});

test('DOM: positive control - a click outside the avatar but inside the row selects it, Enter/Space on the row too', async () => {
  await withDom(PRIMARY, async c => {
    await c.act(() => { c.doc.getElementById('row-text').click(); });
    assert.deepEqual(c.selections, ['click']);
    for (const key of ['Enter', ' ']) assert.equal(c.key(c.row(), key).defaultPrevented, true);
    assert.equal(c.key(c.row(), 'a').defaultPrevented, false);
    assert.deepEqual(c.selections, ['click', 'key', 'key'], 'the row handlers are connected, so the isolation test is not vacuous');
  });
});
