import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {after, test} from 'node:test';

const originalFetch = globalThis.fetch;
const requests = [];
const responses = [];
globalThis.fetch = async (input, init = {}) => {
  requests.push({url: String(input), method: init.method ?? 'GET', body: init.body});
  const response = responses.shift();
  assert.ok(response, 'unexpected API request');
  return typeof response === 'function' ? response(init) : response;
};

const {WaitRequestError, attachSessionRun, releaseSessionRunWait, steerSessionRun, streamSessionRun} = await import('./api.ts');

after(() => {
  globalThis.fetch = originalFetch;
});

function sse(event, data) {
  return `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
}

function streamResponse(events) {
  const body = events.map(({event, data}) => sse(event, data)).join('');
  return new Response(body, {headers: {'Content-Type': 'text/event-stream'}});
}

test('streamSessionRun and attachSessionRun forward valid wait_controls and ignore malformed ones', async () => {
  requests.length = 0;
  responses.length = 0;
  const validPayload = {
    turn_id: 'turn-1',
    seq: 2,
    active: [{
      wait_id: 'w_abc',
      call_id: 'call_1',
      effective_wait_ms: 60000,
      started_at: '2026-01-01T00:00:00Z',
      deadline_at: '2026-01-01T00:01:00Z',
      can_stop: true,
      messages: 'Checking files',
    }],
    call_messages: {call_1: 'Checking files'},
    latest_reply: {call_id: 'call_1', messages: 'Checking files', seq: 1},
  };

  responses.push(
    streamResponse([
      {event: 'run', data: {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
      {event: 'wait_controls', data: {turn_id: 'turn-1', seq: -1, active: []}},
      {event: 'wait_controls', data: {turn_id: 'turn-1', seq: 1, active: [{wait_id: 'bad'}]}},
      {event: 'wait_controls', data: {turn_id: 'turn-1', seq: 1, active: [], call_messages: {a: 123}}},
      {event: 'wait_controls', data: {turn_id: 'turn-1', seq: 1, active: [], latest_reply: {call_id: 'c', messages: 'm', seq: -5}}},
      {event: 'wait_controls', data: validPayload},
      {event: 'completed', data: {message: {id: 'turn-1', sender: 'assistant', status: 'complete', text: 'done', timestamp: '2026-01-01T00:01:00Z', parts: [{type: 'text', text: 'done'}]}, committed: true}},
      {event: 'done', data: {}},
    ]),
    streamResponse([
      {event: 'run', data: {turn_id: 'turn-2', started_at: '2026-01-01T00:02:00Z', status: 'running'}},
      {event: 'wait_controls', data: {...validPayload, turn_id: 'turn-2', seq: 4}},
      {event: 'completed', data: {message: {id: 'turn-2', sender: 'assistant', status: 'complete', text: 'done', timestamp: '2026-01-01T00:03:00Z', parts: [{type: 'text', text: 'done'}]}, committed: true}},
      {event: 'done', data: {}},
    ]),
  );

  const streamed = [];
  await streamSessionRun('sess-1', 'hello', {
    onWaitControls: (turnId, state) => streamed.push({turnId, state}),
  });
  assert.deepEqual(streamed, [{turnId: 'turn-1', state: validPayload}]);

  const attached = [];
  await attachSessionRun('sess-1', {
    onWaitControls: (turnId, state) => attached.push({turnId, state}),
  });
  assert.deepEqual(attached, [{turnId: 'turn-2', state: {...validPayload, turn_id: 'turn-2', seq: 4}}]);
});

test('releaseSessionRunWait posts to /run/wait/release and propagates errors', async () => {
  requests.length = 0;
  responses.length = 0;
  responses.push(
    new Response(
      JSON.stringify({
        wait_release: {
          wait_id: 'w_1',
          call_id: 'call_1',
          request_id: 'req_1',
          status: 'released',
          elapsed_ms: 1200,
          remaining_ms: 58800,
        },
      }),
      {status: 200, headers: {'Content-Type': 'application/json'}},
    ),
    new Response(
      JSON.stringify({error: 'the async wait has already finished'}),
      {status: 409, headers: {'Content-Type': 'application/json'}},
    ),
    new Response(
      JSON.stringify({wait_release: {wait_id: 'w_1', status: 'nope'}}),
      {status: 200, headers: {'Content-Type': 'application/json'}},
    ),
  );

  const ok = await releaseSessionRunWait(
    'sess/1',
    {wait_id: 'w_1', request_id: 'req_1', message: 'Status?'},
    'worker',
  );
  assert.equal(requests[0].method, 'POST');
  assert.match(requests[0].url, /\/sessions\/sess%2F1\/run\/wait\/release\?profile=worker$/);
  assert.deepEqual(JSON.parse(requests[0].body), {
    wait_id: 'w_1',
    request_id: 'req_1',
    message: 'Status?',
  });
  assert.equal(ok.status, 'released');
  assert.equal(ok.remaining_ms, 58800);

  await assert.rejects(
    () => releaseSessionRunWait('sess-1', {wait_id: 'w_1', request_id: 'req_2'}),
    err => err instanceof WaitRequestError && err.status === 409 && /already finished/.test(err.message),
  );
  await assert.rejects(
    () => releaseSessionRunWait('sess-1', {wait_id: 'w_1', request_id: 'req_3'}),
    /invalid wait release data/,
  );
});

test('steerSessionRun posts to /run/steer and propagates WaitRequestError', async () => {
  requests.length = 0;
  responses.length = 0;
  responses.push(
    new Response(
      JSON.stringify({steer: {turn_id: 'turn-1', pending: 1}}),
      {status: 202, headers: {'Content-Type': 'application/json'}},
    ),
    new Response(
      JSON.stringify({error: 'no run of this session is running; start a run instead'}),
      {status: 404, headers: {'Content-Type': 'application/json'}},
    ),
    new Response(
      JSON.stringify({steer: {turn_id: 'turn-1'}}),
      {status: 202, headers: {'Content-Type': 'application/json'}},
    ),
  );

  const ok = await steerSessionRun('sess/1', 'Continue please', 'worker');
  assert.equal(requests[0].method, 'POST');
  assert.match(requests[0].url, /\/sessions\/sess%2F1\/run\/steer\?profile=worker$/);
  assert.deepEqual(JSON.parse(requests[0].body), {input: 'Continue please'});
  assert.deepEqual(ok, {turn_id: 'turn-1', pending: 1});

  await assert.rejects(
    () => steerSessionRun('sess-1', 'Hello'),
    err => err instanceof WaitRequestError && err.status === 404,
  );
  await assert.rejects(
    () => steerSessionRun('sess-1', 'Hello'),
    /invalid steer data/,
  );
});

test('App wires waitControls per view, steer/follow-up continuity, and never routes per-call Stop to stopSessionRun', () => {
  const appSource = readFileSync(new URL('./App.tsx', import.meta.url), 'utf8');
  const drawerSource = readFileSync(new URL('./components/WaitMessagesDrawer.tsx', import.meta.url), 'utf8');
  const partsSource = readFileSync(new URL('./components/TranscriptParts.tsx', import.meta.url), 'utf8');

  assert.equal((appSource.match(/onWaitControls:/g) ?? []).length, 2);
  assert.match(appSource, /waitMessagesDrawerFor\(\{viewKey: pane\.viewKey, session: pane\.session, title: pane\.label, isRunning: pane\.isRunning\}\)/);
  assert.match(appSource, /steerSessionRun/);
  assert.match(appSource, /onSubmitSteer=/);
  assert.match(appSource, /onSubmitFollowUp=/);
  assert.match(appSource, /preserveWaitBox/);
  assert.equal(drawerSource.includes('stopSessionRun'), false);
  assert.equal(partsSource.includes('stopSessionRun'), false);
  assert.equal(partsSource.includes('/run/stop'), false);
});
