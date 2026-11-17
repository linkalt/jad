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

test('SOURCE ONLY: footer wires the details and the row guards the DOM model below mirrors are still present', () => {
  const src = readFileSync(new URL('./components/TranscriptRow.tsx', import.meta.url), 'utf8');
  assert.match(src, /<MessageHistoryDetails message=\{message\} \/>/);
  assert.match(src, /target\.closest\('a, button, input, textarea, select'\)/);
  assert.match(src, /event\.target !== event\.currentTarget \|\| \(event\.key !== 'Enter' && event\.key !== ' '\)/);
  assert.match(src, /if \(window\.getSelection\(\)\?\.toString\(\)\) return;/);
  const comp = readFileSync(new URL('./components/MessageHistoryDetails.tsx', import.meta.url), 'utf8');
  assert.match(comp, /stopPropagation/);
});


// ---- DOM behaviour (jsdom executes the REAL compiled MessageHistoryDetails) ----
// Boundary: the surrounding row is a small stand-in whose onClick/onKeyDown copy the guards of
// TranscriptRow (pinned by the source test above). TranscriptRow itself and a browser are NOT mounted.
// jsdom does not turn synthetic Enter/Space keydown into the native button click; that default action
// is the HTML <button> contract and is not observed here. What IS executed: the button's native click
// path (a click event on the trigger) and how key events propagate.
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
  React.createElement('p', {id: 'row-text'}, 'message body outside the disclosure'),
  React.createElement(MessageHistoryDetails, {message}));
  const doc = dom.window.document;
  const ctx = {
    dom, doc, selections,
    row: () => doc.querySelector('[data-testid="row"]'),
    button: () => doc.querySelector('button'),
    region: () => doc.getElementById(ctx.button().getAttribute('aria-controls')),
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

const PLAN = {settings: req({mode: 'plan', reasoning: {effort: 'high'}}), ui: {kind: 'steer'}};

// Opens the disclosure and returns a rendered text node element that lives INSIDE the expanded region.
async function openAndPickContent(c) {
  await c.act(() => { c.button().click(); });
  const region = c.region();
  assert.ok(region, 'aria-controls resolves to a rendered region');
  const target = [...region.querySelectorAll('span')].find(el => el.textContent === 'Mode: plan');
  assert.ok(target, 'a settings text element exists inside the expanded region');
  assert.ok(c.row().contains(region), 'the region is inside the row');
  assert.ok(region.contains(target) && c.row().contains(target), 'target is inside region and row');
  assert.ok(!c.button().contains(target), 'target is not the trigger');
  assert.ok(!target.closest('a, button, input, textarea, select'), 'target is not covered by the row\'s interactive-descendant guard');
  return {region, target};
}

test('DOM: trigger is a focusable, enabled native button with a name and ARIA linkage', async () => {
  await withDom(PLAN, async c => {
    const b = c.button();
    assert.ok(b, 'trigger exists');
    assert.equal(b.tagName, 'BUTTON');
    assert.equal(b.getAttribute('type'), 'button');
    assert.equal(b.disabled, false);
    assert.equal(b.tabIndex, 0);
    assert.ok(b.textContent.includes('Details'), 'accessible name text');
    b.focus();
    assert.equal(c.doc.activeElement, b, 'trigger can take focus');
    assert.equal(b.getAttribute('aria-expanded'), 'false');
    const id = b.getAttribute('aria-controls');
    assert.ok(id, 'aria-controls is set');
    await c.act(() => { b.click(); });
    assert.equal(b.getAttribute('aria-expanded'), 'true');
    const region = c.doc.getElementById(id);
    assert.ok(region && region.textContent.includes('Mode: plan'), 'aria-controls names the region holding the settings');
    assert.ok(!region.contains(b));
    await c.act(() => { b.click(); });
    assert.equal(b.getAttribute('aria-expanded'), 'false');
  });
});

test('DOM: a click on the trigger toggles it and does not select the row (trigger case)', async () => {
  await withDom(PLAN, async c => {
    await c.act(() => { c.button().click(); });
    assert.equal(c.button().getAttribute('aria-expanded'), 'true');
    await c.act(() => { c.button().click(); });
    assert.equal(c.button().getAttribute('aria-expanded'), 'false');
    assert.deepEqual(c.selections, [], 'trigger clicks never select the row');
  });
});

test('DOM: a click on expanded settings text does not select the row (expanded-content case)', async () => {
  await withDom(PLAN, async c => {
    const {region, target} = await openAndPickContent(c);
    await c.act(() => { target.click(); });
    assert.deepEqual(c.selections, [], 'click on expanded text must not reach the row');
    // every text element inside the expanded region behaves the same, including the region itself
    for (const el of [region, ...region.querySelectorAll('*')]) {
      await c.act(() => { el.click(); });
    }
    assert.deepEqual(c.selections, [], 'no element inside the disclosure selects the row');
  });
});

test('DOM: positive control - a click outside the disclosure but inside the row does select it', async () => {
  await withDom(PLAN, async c => {
    await openAndPickContent(c);
    const outside = c.doc.getElementById('row-text');
    assert.ok(c.row().contains(outside) && !c.region().contains(outside));
    await c.act(() => { outside.click(); });
    assert.deepEqual(c.selections, ['click'], 'the row handler is connected and actionable');
    // and the row does see a click that lands directly on it
    await c.act(() => { c.row().click(); });
    assert.deepEqual(c.selections, ['click', 'click']);
  });
});

test('DOM: Enter/Space keydown on the trigger or expanded text does not select the row nor block the native action', async () => {
  await withDom(PLAN, async c => {
    const {target} = await openAndPickContent(c);
    for (const el of [c.button(), target]) {
      for (const key of ['Enter', ' ']) {
        const ev = c.key(el, key);
        assert.equal(ev.defaultPrevented, false, `row must not preventDefault ${JSON.stringify(key)} on a descendant (that would cancel native button activation)`);
      }
    }
    assert.deepEqual(c.selections, [], 'descendant key events never select the row');
  });
});

test('DOM: positive control - Enter and Space on the row itself select it', async () => {
  await withDom(PLAN, async c => {
    for (const key of ['Enter', ' ']) {
      const ev = c.key(c.row(), key);
      assert.equal(ev.defaultPrevented, true);
    }
    assert.equal(c.key(c.row(), 'a').defaultPrevented, false, 'other keys are ignored');
    assert.deepEqual(c.selections, ['key', 'key'], 'the row key handler is connected, so the descendant case above is not vacuous');
  });
});
