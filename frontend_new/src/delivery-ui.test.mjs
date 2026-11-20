// The server's whole-turn delivery fact on the client: receive boundary, rendering, hydration and the
// live-to-canonical handoff. The real components render through Vite's SSR loader.
process.env.TZ = 'UTC';

import assert from 'node:assert/strict';
import {after, test} from 'node:test';
import React from 'react';
import {renderToStaticMarkup} from 'react-dom/server';

const originalFetch = globalThis.fetch;
const responses = [];
globalThis.fetch = async () => {
  const response = responses.shift();
  assert.ok(response, 'unexpected API request');
  return response;
};

const {
  attachSessionRun,
  fetchSession,
  fetchSessionHistory,
  fetchSessionMessage,
  streamSessionRun,
} = await import('./api.ts');
const {
  formatDeliveredTime,
  parseDeliveredAt,
  sanitizeMessageAnnotations,
  withCurrentDelivery,
} = await import('./message-annotations.ts');
const {
  applyAssistantPresentationOp,
  applyLifecycleOpToAssistant,
  selectAssistantRender,
} = await import('./assistant-presentation.ts');
const {createServer} = await import('vite');
const {readFileSync} = await import('node:fs');

const server = await createServer({
  root: new URL('..', import.meta.url).pathname,
  server: {middlewareMode: true},
  appType: 'custom',
  logLevel: 'error',
});
const {AssistantMessage, assistantDeliveryTime} = await server.ssrLoadModule('/src/components/AssistantMessage.tsx');
const {TranscriptRow} = await server.ssrLoadModule('/src/components/TranscriptRow.tsx');

after(async () => {
  globalThis.fetch = originalFetch;
  delete globalThis.window;
  await server.close();
});

const DELIVERED = '2026-01-01T15:41:09.123456789Z';
const CREATED = '3:04 PM';
const text = html => html.replace(/<style[\s\S]*?<\/style>/g, '').replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ');
const render = element => {
  globalThis.window = {localStorage: {getItem: () => null, setItem() {}, removeItem() {}}};
  return text(renderToStaticMarkup(element));
};
const assistant = (extra = {}) => ({
  id: 'a1',
  sender: 'assistant',
  text: 'answer',
  timestamp: CREATED,
  parts: [{type: 'text', text: 'answer'}],
  status: 'complete',
  ...extra,
});
const renderRow = message => render(React.createElement(AssistantMessage, {message}));

function jsonResponse(payload) {
  return new Response(JSON.stringify(payload), {headers: {'Content-Type': 'application/json'}});
}
function streamResponse(events) {
  return new Response(
    events.map(({event, data}) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`).join(''),
    {headers: {'Content-Type': 'text/event-stream'}},
  );
}

test('deliveredAt accepts ordinary and fractional UTC RFC 3339 and keeps the original string', () => {
  for (const value of [
    '2026-01-01T15:41:09Z',
    '2026-01-01T15:41:09.1Z',
    '2026-01-01T15:41:09.123Z',
    DELIVERED,
    '2024-02-29T00:00:00Z',
  ]) {
    assert.equal(parseDeliveredAt(value), value);
  }
});

test('deliveredAt rejects anything that is not a valid UTC RFC 3339 instant', () => {
  for (const value of [
    undefined, null, 0, 1767282069000, true, {}, [], '', ' ',
    '2026-01-01', '2026-01-01 15:41:09Z', '2026-01-01T15:41Z', '2026-01-01T15:41:09',
    '2026-01-01T15:41:09+00:00', '2026-01-01T15:41:09+05:00', '2026-01-01T15:41:09.Z',
    '2026-01-01T15:41:09.1234567890Z', '2026-13-01T15:41:09Z', '2026-02-30T15:41:09Z',
    '2025-02-29T00:00:00Z', '2026-01-01T24:00:00Z', '2026-01-01T15:60:09Z', '2026-01-01T15:41:60Z',
    ' 2026-01-01T15:41:09Z', '2026-01-01T15:41:09Z ', 'yesterday', 'Jan 1 2026 3:41 PM',
  ]) {
    assert.equal(parseDeliveredAt(value), undefined, JSON.stringify(value));
  }
});

test('the delivery time is the viewer-local hour and minute, never a replacement clock', () => {
  assert.equal(
    formatDeliveredTime(DELIVERED),
    new Date(Date.UTC(2026, 0, 1, 15, 41)).toLocaleTimeString([], {hour: 'numeric', minute: '2-digit'}),
  );
  assert.match(formatDeliveredTime(DELIVERED), /41/);
  assert.equal(formatDeliveredTime(undefined), undefined);
  assert.equal(formatDeliveredTime('soon'), undefined);
});

test('the common receive boundary keeps proof only on a finished assistant message', () => {
  const base = {id: 'm', text: 't', timestamp: CREATED, parts: []};
  assert.equal(sanitizeMessageAnnotations({...base, sender: 'assistant', status: 'complete', deliveredAt: DELIVERED}).deliveredAt, DELIVERED);
  assert.equal(sanitizeMessageAnnotations({...base, sender: 'assistant', deliveredAt: DELIVERED}).deliveredAt, DELIVERED);
  for (const message of [
    {...base, sender: 'assistant', status: 'streaming', deliveredAt: DELIVERED},
    {...base, sender: 'user', deliveredAt: DELIVERED},
    {...base, sender: 'system', deliveredAt: DELIVERED},
    {...base, sender: 'assistant', status: 'complete', deliveredAt: 'tomorrow'},
    {...base, sender: 'assistant', status: 'complete', deliveredAt: 12},
    {...base, sender: 'assistant', status: 'complete'},
  ]) {
    const sanitized = sanitizeMessageAnnotations(message);
    assert.equal('deliveredAt' in sanitized, false, JSON.stringify(message));
    assert.equal(sanitized.text, 't', 'an invalid claim never rejects otherwise valid content');
  }
});

test('every read seam carries the exact field: snapshot, page, history, whole message and both terminal frames', async () => {
  const row = assistant({id: 'row', deliveredAt: DELIVERED});
  const running = assistant({id: 'run', status: 'streaming', deliveredAt: DELIVERED});
  responses.push(
    jsonResponse({sessions: [], messages: [row, running], page: {has_more: false}}),
    jsonResponse({messages: [row, assistant({id: 'bad', deliveredAt: 'soon'}), {...assistant({id: 'usr'}), sender: 'user', deliveredAt: DELIVERED}]}),
    jsonResponse({message: row}),
  );
  const snapshot = await fetchSession('s1');
  assert.equal(snapshot.value.messages[0].deliveredAt, DELIVERED);
  assert.equal('deliveredAt' in snapshot.value.messages[1], false, 'a streaming row never shows the fact');
  const history = await fetchSessionHistory('s1');
  assert.equal(history.value.messages[0].deliveredAt, DELIVERED);
  assert.equal('deliveredAt' in history.value.messages[1], false);
  assert.equal('deliveredAt' in history.value.messages[2], false);
  assert.equal((await fetchSessionMessage('s1', 'row')).deliveredAt, DELIVERED);

  const terminal = assistant({id: 'turn-1', deliveredAt: DELIVERED});
  const frames = [
    {event: 'run', data: {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
    {event: 'ui.message', data: {message: assistant({id: 'turn-1', status: 'streaming', deliveredAt: DELIVERED})}},
    {event: 'ui.message', data: {message: terminal}},
    {event: 'completed', data: {message: terminal, committed: true}},
    {event: 'done', data: {}},
  ];
  for (const run of [
    options => streamSessionRun('s1', 'hi', options),
    options => attachSessionRun('s1', options),
  ]) {
    responses.push(streamResponse(frames));
    const seen = [];
    const completed = [];
    const result = await run({onMessage: m => seen.push(m), onCompleted: m => completed.push(m)});
    assert.equal('deliveredAt' in seen[0], false, 'the streaming frame carries no proof');
    assert.equal(seen[1].deliveredAt, DELIVERED);
    assert.equal(completed[0].deliveredAt, DELIVERED);
    assert.equal(result.message?.deliveredAt, DELIVERED);
  }
});

test('the footer shows the delivery time in place of the creation time, then the Delivered status without a time', () => {
  const html = renderRow(assistant({deliveredAt: DELIVERED}));
  const delivered = formatDeliveredTime(DELIVERED);
  assert.ok(html.includes(delivered), html);
  assert.notEqual(delivered, CREATED);
  assert.equal(html.includes(CREATED), false, 'the creation time is not shown');
  assert.ok(html.includes('Delivered'), html);
  assert.equal(/Delivered\s*\d/.test(html), false, 'no time beside Delivered');
  assert.ok(html.indexOf(delivered) < html.indexOf('Delivered'), 'time slot precedes the status');
  assert.equal(assistantDeliveryTime(assistant({deliveredAt: DELIVERED})), delivered);
});

test('no time and no Delivered without the explicit fact, whatever status or timestamp say', () => {
  for (const message of [
    assistant(),
    assistant({status: 'complete', timestamp: CREATED}),
    assistant({status: undefined}),
    assistant({status: 'streaming', deliveredAt: DELIVERED}),
    assistant({deliveredAt: 'garbage'}),
    assistant({deliveredAt: undefined}),
  ]) {
    const html = renderRow(message);
    assert.equal(/Delivered/.test(html), false, JSON.stringify(message));
    assert.equal(html.includes(CREATED), false, JSON.stringify(message));
    assert.ok(html.includes('answer'));
    assert.equal(assistantDeliveryTime(message), undefined, JSON.stringify(message));
  }
  assert.equal(assistantDeliveryTime(null), undefined);
});

test('a prior delivered turn keeps its own time while another run has none', () => {
  const prior = assistant({id: 'old', timestamp: '1:00 PM', deliveredAt: '2026-01-01T13:07:00Z'});
  const current = assistant({id: 'cur', status: 'streaming', ui: {turnId: 'turn-2'}});
  const selection = selectAssistantRender([prior, current], [prior, current], {
    attemptId: 1, turnId: 'turn-2', message: {...current, parts: []}, revision: 1,
  });
  assert.deepEqual(selection.rows.map(m => m.id), ['old']);
  const priorHtml = renderRow(selection.rows[0]);
  assert.ok(priorHtml.includes(formatDeliveredTime('2026-01-01T13:07:00Z')));
  assert.equal(priorHtml.includes('1:00 PM'), false);
  assert.ok(priorHtml.includes('Delivered'));
  assert.equal(/Delivered\s*\d/.test(priorHtml), false);
  assert.ok(priorHtml.indexOf(formatDeliveredTime('2026-01-01T13:07:00Z')) < priorHtml.indexOf('Delivered'));
  assert.equal(/Delivered/.test(renderRow(selection.liveMessage)), false);
});

test('the user Read status and the copy/fork controls are unchanged', () => {
  const user = render(React.createElement(TranscriptRow, {
    message: {id: 'u', sender: 'user', text: 'q', timestamp: '3:00 PM', parts: [{type: 'text', text: 'q'}], deliveredAt: DELIVERED},
  }));
  assert.ok(user.includes('Read'));
  assert.equal(/Delivered/.test(user), false);
  assert.equal(/Read \d/.test(user), false);
  const forked = render(React.createElement(AssistantMessage, {message: assistant({deliveredAt: DELIVERED}), onForkAfter: () => {}}));
  assert.ok(forked.includes(formatDeliveredTime(DELIVERED)));
  assert.ok(forked.includes('Delivered'));
  assert.equal(/Delivered\s*\d/.test(forked), false);
  assert.equal(forked.includes('3:04 PM'), false);
  assert.ok(forked.indexOf(formatDeliveredTime(DELIVERED)) < forked.indexOf('Delivered'));
});

// --- hydration ---

test('a whole-message fetch enriches content but the published row owns the delivery fact', () => {
  const full = assistant({text: 'whole', parts: [{type: 'text', text: 'whole'}]});
  // an earlier fetch without proof cannot erase the current proof
  const enriched = withCurrentDelivery(full, assistant({deliveredAt: DELIVERED}));
  assert.equal(enriched.deliveredAt, DELIVERED);
  assert.equal(enriched.text, 'whole');
  // a stale fetch that carries a fact cannot stamp a row the snapshot did not
  const stale = withCurrentDelivery(assistant({deliveredAt: '2025-01-01T00:00:00Z'}), assistant());
  assert.equal('deliveredAt' in stale, false);
  // and it cannot override the row's own time
  assert.equal(withCurrentDelivery(assistant({deliveredAt: '2025-01-01T00:00:00Z'}), assistant({deliveredAt: DELIVERED})).deliveredAt, DELIVERED);
  // an unchanged fact returns the same object
  assert.equal(withCurrentDelivery(full, assistant()), full);
});

test('App applies the current row delivery to the cached overlay, delayed main rows and delayed history rows', () => {
  const app = readFileSync(new URL('./App.tsx', import.meta.url), 'utf8');
  const hydrate = app.slice(app.indexOf('const applyHydrated = useCallback('), app.indexOf('const loadFullMessage = useCallback('));
  assert.match(hydrate, /withCurrentDelivery\(hydrated, message\)/);
  const load = app.slice(app.indexOf('const loadFullMessage = useCallback('), app.indexOf('// How much of the transcript is still on the server'));
  assert.match(load, /next\[index\] = withCurrentDelivery\(full, existing\[index\]!\)/);
  assert.match(load, /messages\[index\] = withCurrentDelivery\(full, block\.messages\[index\]!\)/);
  assert.match(load, /updateHistoryBlocks\(blocks => \{\s*const block = blocks\[uiId\];/);
  assert.doesNotMatch(load, /= full;/);
});

// --- the live message and its canonical handoff ---

const VIEW = 'root:s1';
const TURN = 'turn-1';
const liveTerminal = (extra = {}) => ({
  id: 'live-1',
  sender: 'assistant',
  text: 'done',
  timestamp: CREATED,
  parts: [{type: 'text', text: 'done'}],
  status: 'complete',
  ui: {turnId: TURN},
  responseIds: ['r1'],
  ...extra,
});
const canonicalRow = (extra = {}) => ({
  id: 'a-r1',
  sender: 'assistant',
  text: 'done',
  timestamp: CREATED,
  status: 'complete',
  ui: {turnId: TURN},
  responseIds: ['r1'],
  ...extra,
});
const user = {id: 'u1', sender: 'user', text: 'q', timestamp: CREATED};

function endedRecord(message) {
  let state = {};
  state = applyLifecycleOpToAssistant(state, {kind: 'attempt', viewKey: VIEW, attemptId: 1, turnId: TURN});
  state = applyAssistantPresentationOp(state, {kind: 'message', viewKey: VIEW, attemptId: 1, message});
  state = applyLifecycleOpToAssistant(state, {kind: 'terminal', viewKey: VIEW, attemptId: 1});
  return state;
}
const canonicalOp = (messages, barrier) => ({
  kind: 'canonical',
  viewKey: VIEW,
  messages,
  terminal: {attemptId: 1, outcome: 'completed', retainPartialContent: false},
  satisfiesServerEndBarrier: barrier,
  isPublished: () => true,
});
const shown = (rows, live) => [...rows.map(m => `row:${m.id}`), ...(live === null ? [] : [`live:${live.id}`])];

test('a long running message shows no delivery despite canonical status complete', () => {
  const streaming = liveTerminal({status: 'streaming', responseIds: ['r1']});
  let state = applyLifecycleOpToAssistant({}, {kind: 'attempt', viewKey: VIEW, attemptId: 1, turnId: TURN});
  state = applyAssistantPresentationOp(state, {kind: 'message', viewKey: VIEW, attemptId: 1, message: streaming});
  const canonical = [user, canonicalRow()];
  const selection = selectAssistantRender(canonical, canonical, state[VIEW]);
  assert.equal(selection.liveMessage.deliveredAt, undefined);
  assert.equal(/Delivered/.test(renderRow(canonical[1])), false);
  assert.equal(/Delivered/.test(renderRow(selection.liveMessage)), false);
});

test('a pre-success canonical row without the fact keeps the one owned terminal representation', () => {
  const terminal = liveTerminal({deliveredAt: DELIVERED});
  const state = endedRecord(terminal);
  const stale = [user, canonicalRow()];
  const selection = selectAssistantRender(stale, stale, state[VIEW]);
  assert.deepEqual(shown(selection.rows, selection.liveMessage), ['row:u1', 'live:live-1']);
  assert.equal(selection.liveMessage.deliveredAt, DELIVERED);
  // a snapshot that began before server end does not retire it
  assert.equal(applyAssistantPresentationOp(state, canonicalOp(stale, false)), state);
});

test('a fresh attributable row with the fact takes over and the record retires', () => {
  const state = endedRecord(liveTerminal({deliveredAt: DELIVERED}));
  const fresh = [user, canonicalRow({deliveredAt: DELIVERED})];
  const selection = selectAssistantRender(fresh, fresh, state[VIEW]);
  assert.deepEqual(shown(selection.rows, selection.liveMessage), ['row:u1', 'row:a-r1']);
  const takenOver = renderRow(selection.rows[1]);
  assert.ok(takenOver.includes(formatDeliveredTime(DELIVERED)));
  assert.ok(takenOver.includes('Delivered'));
  assert.equal(/Delivered\s*\d/.test(takenOver), false);
  assert.equal(VIEW in applyAssistantPresentationOp(state, canonicalOp(fresh, false)), false);
});

test('a post-end snapshot that cannot represent the proof does not strand the live message', () => {
  const state = endedRecord(liveTerminal({deliveredAt: DELIVERED}));
  const cannot = [user, canonicalRow()];
  assert.equal(VIEW in applyAssistantPresentationOp(state, canonicalOp(cannot, true)), false);
});

test('legacy, unattributed or other-turn canonical rows are never waited for', () => {
  const state = endedRecord(liveTerminal({deliveredAt: DELIVERED}));
  const plain = endedRecord(liveTerminal());
  for (const row of [
    canonicalRow({ui: undefined}),
    canonicalRow({ui: {turnId: 'turn-0'}}),
    canonicalRow({ui: {turnId: 7}}),
  ]) {
    const rows = [user, row];
    // exactly what a message without the fact does with the same rows
    const expected = selectAssistantRender(rows, rows, plain[VIEW]);
    const actual = selectAssistantRender(rows, rows, state[VIEW]);
    assert.equal(actual.covered, expected.covered, JSON.stringify(row.ui));
    assert.equal(actual.liveMessage === null, expected.liveMessage === null, JSON.stringify(row.ui));
    assert.equal(
      VIEW in applyAssistantPresentationOp(state, canonicalOp(rows, false)),
      VIEW in applyAssistantPresentationOp(plain, canonicalOp(rows, false)),
      JSON.stringify(row.ui),
    );
  }
  const legacy = [user, canonicalRow({ui: undefined})];
  assert.equal(selectAssistantRender(legacy, legacy, state[VIEW]).covered, true);
});

test('a message without the fact hands off exactly as before', () => {
  const state = endedRecord(liveTerminal());
  const rows = [user, canonicalRow()];
  assert.equal(selectAssistantRender(rows, rows, state[VIEW]).covered, true);
  assert.equal(VIEW in applyAssistantPresentationOp(state, canonicalOp(rows, false)), false);
});

test('content that arrived after the settled revision never shows the terminal proof', () => {
  let state = endedRecord(liveTerminal({deliveredAt: DELIVERED}));
  state = applyAssistantPresentationOp(state, {kind: 'delta', viewKey: VIEW, attemptId: 1, messageId: 'live-1', index: 0, append: ' more'});
  const selection = selectAssistantRender([user], [user], state[VIEW]);
  assert.equal(selection.liveMessage.deliveredAt, undefined);
});

test('the owned live bubble renders the same delivery footer as the canonical row', () => {
  const pane = readFileSync(new URL('./components/ViewPane.tsx', import.meta.url), 'utf8');
  assert.match(pane, /assistantDeliveryTime\(liveMessage\)/);
  assert.match(pane, /<DeliveryStatus status="delivered" \/>/);
  assert.doesNotMatch(pane, /MessageDeliveryStatus/);
  assert.doesNotMatch(pane, /liveMessage\??\.timestamp/);
  const row = readFileSync(new URL('./components/AssistantMessage.tsx', import.meta.url), 'utf8');
  assert.match(row, /assistantDeliveryTime\(message\)/);
  assert.match(row, /deliveredTime !== undefined \? <DeliveryStatus status="delivered" \/> : null/);
  assert.doesNotMatch(row, /MessageDeliveryStatus|message\.timestamp/);
});
