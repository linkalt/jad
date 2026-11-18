import assert from 'node:assert/strict';
import {after, test} from 'node:test';

const originalFetch = globalThis.fetch;
const requests = [];
const responses = [];

globalThis.fetch = async (input, init = {}) => {
  requests.push({
    url: String(input),
    method: init.method ?? 'GET',
    body: init.body,
    signal: init.signal,
  });
  const response = responses.shift();
  assert.ok(response, 'unexpected API request');
  return typeof response === 'function' ? response(init) : response;
};

const {
  WaitRequestError,
  attachSessionRun,
  fetchSession,
  fetchSessionHistory,
  fetchSessionMessage,
  fetchSessions,
  isValidClientMessageId,
  steerSessionRun,
  streamSessionRun,
} = await import('./api.ts');
const {sanitizeMessageAnnotations} = await import('./message-annotations.ts');
const {applyPart, applyPartDelta} = await import('./messagePatch.ts');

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

function jsonResponse(payload, status = 200) {
  return new Response(JSON.stringify(payload), {
    status,
    headers: {'Content-Type': 'application/json'},
  });
}

function baseMessage(overrides = {}) {
  return {
    id: 'msg-1',
    sender: 'user',
    text: 'hello',
    timestamp: '2026-01-01T00:00:00Z',
    parts: [{type: 'text', text: 'hello'}],
    ...overrides,
  };
}

test('sanitizes projected ui, settings, and responseIds across fetchSession, fetchSessionHistory, fetchSessionMessage, and fetchSessions', async () => {
  requests.length = 0;
  responses.length = 0;

  const validUser = baseMessage({
    id: 'session-user-o1',
    sender: 'user',
    cursor: 1,
    ui: {
      turnId: 'turn-1',
      clientMessageId: 'cli-1',
      kind: 'plan_execute',
      profile: 'secret-profile',
      model_ref: 'secret-model',
    },
    settings: {
      version: 1,
      scope: 'requested',
      mode: 'plan',
      reasoning: {effort: 'none', provider: 'openai', modelPath: '/secret/path'},
      profile: 'default',
      model_ref: 'gpt-secret',
      modelRef: 'gpt-secret',
      model_path: '/etc/secret',
      modelPath: '/etc/secret',
      modelid: 'm1',
      provider: 'openai',
      app_version: '0.9.0',
      appVersion: '0.9.0',
      raw: {secret: true},
    },
  });
  const validAssistant = baseMessage({
    id: 'resp-a',
    sender: 'assistant',
    status: 'complete',
    ui: {turnId: 'turn-1'},
    responseIds: ['resp-1', 'resp-2'],
  });
  const preparedFutureEffort = baseMessage({
    id: 'session-user-o2',
    sender: 'user',
    ui: {turnId: 'turn-2', clientMessageId: 'bad\nid', kind: 'unknown_kind'},
    settings: {
      version: 1,
      scope: 'prepared_primary',
      mode: 'invalid_mode',
      reasoning: {effort: 'custom-future-effort'},
    },
    responseIds: ['resp-1', 42],
  });
  const badEnvelopeMsg = baseMessage({
    id: 'session-user-o3',
    sender: 'user',
    ui: {version: 1},
    settings: {version: 2, scope: 'requested', mode: 'normal'},
    responseIds: [],
  });
  const badScopeAndDupes = baseMessage({
    id: 'resp-b',
    sender: 'assistant',
    ui: 'not-an-object',
    settings: {version: 1, scope: 'effective', mode: 'normal', reasoning: {effort: 'high'}},
    responseIds: ['resp-1', 'resp-1'],
  });
  const badReasoningType = baseMessage({
    id: 'session-user-o4',
    sender: 'user',
    ui: {clientMessageId: 'c-4', kind: 'steer'},
    settings: {version: 1, scope: 'requested', mode: 'normal', reasoning: {effort: ''}},
    responseIds: 'resp-1',
  });

  responses.push(
    jsonResponse({
      id: 'sess-1',
      session_name: 'One',
      turns: 2,
      messages: [validUser, validAssistant, preparedFutureEffort],
    }),
    jsonResponse({
      messages: [badEnvelopeMsg, badScopeAndDupes],
    }),
    jsonResponse({
      message: badReasoningType,
    }),
    jsonResponse({
      sessions: [{id: 'sess-1', session_name: 'One', turns: 1, messages: [validAssistant]}],
    }),
  );

  const page = await fetchSession('sess-1');
  assert.equal(page.kind, 'ok');
  assert.deepEqual(page.value.messages[0].ui, {
    turnId: 'turn-1',
    clientMessageId: 'cli-1',
    kind: 'plan_execute',
  });
  assert.deepEqual(page.value.messages[0].settings, {
    version: 1,
    scope: 'requested',
    mode: 'plan',
    reasoning: {effort: 'none'},
  });
  assert.equal('profile' in page.value.messages[0].ui, false);
  for (const forbidden of ['profile', 'model_ref', 'modelRef', 'model_path', 'modelPath', 'modelid', 'provider', 'app_version', 'appVersion', 'raw']) {
    assert.equal(forbidden in page.value.messages[0].settings, false);
  }
  assert.equal('provider' in page.value.messages[0].settings.reasoning, false);
  assert.equal('modelPath' in page.value.messages[0].settings.reasoning, false);
  assert.equal('responseIds' in page.value.messages[0], false);

  assert.deepEqual(page.value.messages[1].ui, {turnId: 'turn-1'});
  assert.deepEqual(page.value.messages[1].responseIds, ['resp-1', 'resp-2']);
  assert.equal('settings' in page.value.messages[1], false);

  assert.deepEqual(page.value.messages[2].ui, {turnId: 'turn-2'});
  assert.equal('clientMessageId' in page.value.messages[2].ui, false);
  assert.equal('kind' in page.value.messages[2].ui, false);
  assert.deepEqual(page.value.messages[2].settings, {
    version: 1,
    scope: 'prepared_primary',
    reasoning: {effort: 'custom-future-effort'},
  });
  assert.equal('mode' in page.value.messages[2].settings, false);
  assert.equal('responseIds' in page.value.messages[2], false);

  const history = await fetchSessionHistory('sess-1');
  assert.equal(history.kind, 'ok');
  assert.equal('ui' in history.value.messages[0], false);
  assert.equal('settings' in history.value.messages[0], false);
  assert.equal('responseIds' in history.value.messages[0], false);
  assert.equal(history.value.messages[0].text, 'hello');

  assert.equal('ui' in history.value.messages[1], false);
  assert.equal('settings' in history.value.messages[1], false);
  assert.equal('responseIds' in history.value.messages[1], false);

  const single = await fetchSessionMessage('sess-1', 'session-user-o4');
  assert.deepEqual(single.ui, {clientMessageId: 'c-4', kind: 'steer'});
  assert.deepEqual(single.settings, {version: 1, scope: 'requested', mode: 'normal'});
  assert.equal('reasoning' in single.settings, false);
  assert.equal('responseIds' in single, false);

  const listed = await fetchSessions();
  assert.equal(listed.kind, 'ok');
  assert.deepEqual(listed.value[0].messages?.[0].responseIds, ['resp-1', 'resp-2']);
});

// One complete admitted prepared-primary value shared by the saved-message readers and the live/replayed
// input marker, so both ingress paths are held to the same expectation.
const ADMITTED_PRIMARY_SETTINGS = Object.freeze({
  version: 1,
  scope: 'prepared_primary',
  provider: 'openai',
  model: 'qwen3:30b-a3b',
  mode: 'plan',
  reasoning: Object.freeze({effort: 'high'}),
});

test('saved-message readers keep the complete admitted primary pair on user rows only', async () => {
  requests.length = 0;
  responses.length = 0;
  const admitted = ADMITTED_PRIMARY_SETTINGS;
  const wire = () => ({...admitted, reasoning: {...admitted.reasoning}, model_ref: 'secret-ref', model_path: '/etc/secret', raw: {x: 1}});
  const user = id => baseMessage({id, sender: 'user', ui: {turnId: 't-1'}, settings: wire()});
  const assistant = baseMessage({id: 'resp-p', sender: 'assistant', status: 'complete', ui: {turnId: 't-1'}, settings: wire()});
  responses.push(
    jsonResponse({id: 'sess-p', session_name: 'P', turns: 1, messages: [user('session-user-p1'), assistant]}),
    jsonResponse({messages: [user('session-user-p2'), assistant]}),
    jsonResponse({message: user('session-user-p3')}),
  );
  const page = await fetchSession('sess-p');
  assert.deepEqual(page.value.messages[0].settings, admitted);
  assert.equal('provider' in (page.value.messages[1].settings ?? {}), false);
  assert.equal('model' in (page.value.messages[1].settings ?? {}), false);
  const history = await fetchSessionHistory('sess-p');
  assert.deepEqual(history.value.messages[0].settings, admitted);
  assert.equal('model' in (history.value.messages[1].settings ?? {}), false);
  const single = await fetchSessionMessage('sess-p', 'session-user-p3');
  assert.deepEqual(single.settings, admitted);
  for (const got of [page.value.messages[0].settings, history.value.messages[0].settings, single.settings]) {
    for (const k of ['model_ref', 'model_path', 'raw']) assert.equal(k in got, false);
  }
});

test('sanitizeMessageAnnotations never mutates caller objects and preserves core invalid error behavior', async () => {
  const frozenInput = Object.freeze(
    baseMessage({
      ui: Object.freeze({turnId: 't-1', kind: 'stop_hook', extra: 'drop'}),
      settings: Object.freeze({version: 1, scope: 'requested', mode: 'normal', model_ref: 'secret'}),
      responseIds: Object.freeze(['r1', '']),
    }),
  );
  const sanitized = sanitizeMessageAnnotations(frozenInput);
  assert.notEqual(sanitized, frozenInput);
  assert.deepEqual(sanitized.ui, {turnId: 't-1', kind: 'stop_hook'});
  assert.deepEqual(sanitized.settings, {version: 1, scope: 'requested', mode: 'normal'});
  assert.equal('responseIds' in sanitized, false);
  assert.equal(frozenInput.ui.extra, 'drop');
  assert.equal(frozenInput.settings.model_ref, 'secret');
  assert.deepEqual(frozenInput.responseIds, ['r1', '']);

  responses.length = 0;
  responses.push(
    jsonResponse({message: 'bad'}),
    jsonResponse({not_sessions: true}),
  );
  await assert.rejects(() => fetchSessionMessage('s', 'm'), /invalid message/);
  await assert.rejects(() => fetchSessions(), /invalid sessions/);
});

test('SSE ui.message, completed, and result sanitize annotations and do not resurrect removed responseIds across full frames', async () => {
  requests.length = 0;
  responses.length = 0;

  const firstFrame = baseMessage({
    id: 'turn-1',
    sender: 'assistant',
    status: 'streaming',
    text: 'part 1',
    ui: {turnId: 'turn-1', kind: 'user', extra: 'drop'},
    responseIds: ['resp-1'],
  });
  const secondFrameInvalidProvenance = baseMessage({
    id: 'turn-1',
    sender: 'assistant',
    status: 'streaming',
    text: 'part 2',
    ui: {turnId: 'turn-1'},
    responseIds: ['resp-1', null],
  });
  const completedFrame = baseMessage({
    id: 'turn-1',
    sender: 'assistant',
    status: 'complete',
    text: 'done',
    ui: {turnId: 'turn-1', clientMessageId: 'c-done'},
    settings: {version: 1, scope: 'requested', mode: 'normal', profile: 'secret'},
    responseIds: ['resp-1', 'resp-2'],
  });
  const badCoreMessage = {id: 'broken', sender: 'assistant', text: 'x', timestamp: 't', parts: 'not-array'};

  responses.push(
    streamResponse([
      {event: 'run', data: {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
      {event: 'ui.message', data: {message: firstFrame}},
      {event: 'ui.message', data: {message: badCoreMessage}},
      {event: 'ui.message', data: {message: secondFrameInvalidProvenance}},
      {event: 'completed', data: {message: completedFrame, committed: true}},
      {event: 'done', data: {}},
    ]),
    streamResponse([
      {event: 'run', data: {turn_id: 'turn-2', started_at: '2026-01-01T00:01:00Z', status: 'running'}},
      {
        event: 'ui.message',
        data: {
          message: baseMessage({
            id: 'turn-2',
            sender: 'assistant',
            status: 'complete',
            text: 'via done',
            ui: {turnId: 'turn-2', kind: 'user'},
            responseIds: ['resp-9'],
          }),
        },
      },
      {event: 'done', data: {}},
    ]),
  );

  const seen = [];
  const completed = [];
  const result1 = await streamSessionRun('s1', 'hi', {
    onMessage: msg => seen.push(msg),
    onCompleted: msg => completed.push(msg),
  });
  assert.equal(seen.length, 2);
  assert.deepEqual(seen[0].responseIds, ['resp-1']);
  assert.deepEqual(seen[0].ui, {turnId: 'turn-1', kind: 'user'});
  assert.equal('responseIds' in seen[1], false);
  assert.equal(completed.length, 1);
  assert.deepEqual(completed[0].responseIds, ['resp-1', 'resp-2']);
  assert.equal('profile' in completed[0].settings, false);
  assert.deepEqual(result1.message?.responseIds, ['resp-1', 'resp-2']);

  const doneCompleted = [];
  const result2 = await attachSessionRun('s1', {
    onCompleted: msg => doneCompleted.push(msg),
  });
  assert.deepEqual(doneCompleted[0].responseIds, ['resp-9']);
  assert.deepEqual(result2.message?.responseIds, ['resp-9']);
});

test('clientMessageId validates 1..128 printable ASCII and serializes only when valid on streamSessionRun and steerSessionRun', async () => {
  const maxToken = 'a'.repeat(128);
  const asciiBoundary = ' ~!@#';
  const tooLong = 'a'.repeat(129);
  const validTokens = [maxToken, asciiBoundary, 'tok-1'];
  const invalidTokens = [undefined, '', tooLong, 'bad\nid', 'bad\tid', 'bad\x7f', 'café', 123];

  for (const token of validTokens) {
    assert.equal(isValidClientMessageId(token), true);
  }
  for (const token of invalidTokens) {
    assert.equal(isValidClientMessageId(token), false);
  }

  requests.length = 0;
  responses.length = 0;
  for (let i = 0; i < validTokens.length + invalidTokens.length; i += 1) {
    responses.push(
      streamResponse([
        {event: 'run', data: {turn_id: 't1', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
        {event: 'completed', data: {message: baseMessage({id: 't1', sender: 'assistant', status: 'complete'}), committed: true}},
        {event: 'done', data: {}},
      ]),
    );
  }

  for (const token of validTokens) {
    await streamSessionRun('s1', 'hi', {clientMessageId: token});
    const body = JSON.parse(requests.at(-1).body);
    assert.equal(body.client_message_id, token);
  }
  for (const token of invalidTokens) {
    await streamSessionRun('s1', 'hi', {clientMessageId: token});
    const body = JSON.parse(requests.at(-1).body);
    assert.equal('client_message_id' in body, false);
    assert.deepEqual(body, {input: 'hi', supports_interaction: true});
  }

  requests.length = 0;
  responses.length = 0;
  for (let i = 0; i < validTokens.length + invalidTokens.length; i += 1) {
    responses.push(jsonResponse({steer: {turn_id: 't1', pending: 1, sequence: 1}}, 202));
  }

  const controller = new AbortController();
  for (const token of validTokens) {
    const res = await steerSessionRun('s1', 'steer text', 'worker', controller.signal, token);
    assert.match(requests.at(-1).url, /\/run\/steer\?profile=worker$/);
    assert.equal(requests.at(-1).signal, controller.signal);
    assert.deepEqual(JSON.parse(requests.at(-1).body), {
      input: 'steer text',
      client_message_id: token,
    });
    assert.deepEqual(res, {turn_id: 't1', pending: 1, sequence: 1});
  }
  for (const token of invalidTokens) {
    await steerSessionRun('s1', 'steer text', undefined, undefined, token);
    const body = JSON.parse(requests.at(-1).body);
    assert.deepEqual(body, {input: 'steer text'});
    assert.equal('client_message_id' in body, false);
  }
});

test('steerSessionRun validates sequence leniently on 202 and does not synthesize persistence callbacks', async () => {
  requests.length = 0;
  responses.length = 0;

  const sequenceCases = [
    {raw: 1, expected: 1},
    {raw: Number.MAX_SAFE_INTEGER, expected: Number.MAX_SAFE_INTEGER},
    {raw: 0, expected: undefined},
    {raw: -1, expected: undefined},
    {raw: 1.5, expected: undefined},
    {raw: '2', expected: undefined},
    {raw: Number.MAX_SAFE_INTEGER + 1, expected: undefined},
    {raw: null, expected: undefined},
    {raw: undefined, expected: undefined},
  ];
  for (const entry of sequenceCases) {
    const steer = {turn_id: 't1', pending: 2};
    if (entry.raw !== undefined) {
      steer.sequence = entry.raw;
    }
    responses.push(jsonResponse({steer}, 202));
  }
  responses.push(
    jsonResponse({error: 'not running'}, 404),
    jsonResponse({steer: {turn_id: 123, pending: 1}}, 202),
  );

  for (const entry of sequenceCases) {
    const result = await steerSessionRun('s1', 'hi', undefined, undefined, 'tok-1');
    assert.equal(result.turn_id, 't1');
    assert.equal(result.pending, 2);
    if (entry.expected === undefined) {
      assert.equal('sequence' in result, false);
    } else {
      assert.equal(result.sequence, entry.expected);
    }
  }

  await assert.rejects(
    () => steerSessionRun('s1', 'hi'),
    err => err instanceof WaitRequestError && err.status === 404,
  );
  await assert.rejects(
    () => steerSessionRun('s1', 'hi'),
    /invalid steer data/,
  );
});

test('SSE input, steer, steer_state, and steer_dropped handle valid, legacy, malformed, replayed, and terminal-attach streams', async () => {
  requests.length = 0;
  responses.length = 0;

  const events = [
    {event: 'run', data: {turn_id: 't1', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
    // Invalid turn_id events must be ignored without blocking later callbacks or messages.
    {event: 'input', data: {turn_id: '', has_message: true, message_id: 'm0'}},
    {event: 'steer', data: null},
    {event: 'steer_state', data: {turn_id: 123, persisted_through: 1}},
    {event: 'steer_dropped', data: {inputs: ['a']}},
    // Valid input, plus contradictory has_message:false with message_id.
    {
      event: 'input',
      data: {
        turn_id: 't1',
        has_message: true,
        message_id: 'session-user-o1',
        client_message_id: 'cli-init',
      },
    },
    {
      event: 'input',
      data: {
        turn_id: 't1',
        has_message: false,
        message_id: 'session-user-o999',
        client_message_id: 'bad\nid',
      },
    },
    // Legacy steer frame without new fields, plus enriched steer frame with MAX_SAFE_INTEGER.
    {
      event: 'steer',
      data: {
        turn_id: 't1',
        items: [{type: 'message', role: 'user', content: 'legacy'}],
      },
    },
    {
      event: 'steer',
      data: {
        turn_id: 't1',
        items: [{type: 'message', role: 'user', content: 'new'}],
        has_message: true,
        message_id: 'session-user-o2',
        client_message_id: 'cli-s1',
        sequence: Number.MAX_SAFE_INTEGER,
        persisted_through: Number.MAX_SAFE_INTEGER,
      },
    },
    // Repeated/replayed marker with older sequence must still deliver in stream order.
    {
      event: 'steer',
      data: {
        turn_id: 't1',
        items: [],
        has_message: 'yes',
        message_id: 'session-user-o3',
        client_message_id: 'cli-s0',
        sequence: 1,
        persisted_through: -1,
      },
    },
    // steer_state with and without last, and with independent malformed fields.
    {
      event: 'steer_state',
      data: {
        turn_id: 't1',
        persisted_through: 0,
        closed: false,
      },
    },
    {
      event: 'steer_state',
      data: {
        turn_id: 't1',
        persisted_through: 5,
        closed: true,
        last: 'bad-last',
      },
    },
    {
      event: 'steer_state',
      data: {
        turn_id: 't1',
        persisted_through: 1.5,
        closed: 'true',
        last: {
          has_message: true,
          message_id: 'session-user-o4',
          client_message_id: 'cli-s4',
          sequence: 0,
        },
      },
    },
    // steer_dropped: legacy without messages, and positional descriptors with invalid slot.
    {
      event: 'steer_dropped',
      data: {
        turn_id: 't1',
        inputs: [{type: 'message', role: 'user', content: 'legacy-drop'}],
      },
    },
    {
      event: 'steer_dropped',
      data: {
        turn_id: 't1',
        inputs: ['in-0', 'in-1', 'in-2', 'in-3'],
        messages: [
          {client_message_id: 'c0', sequence: 1, write_failed: false},
          'corrupted-slot',
          {client_message_id: 'c2', sequence: -3, write_failed: true},
          {client_message_id: 'c3'},
        ],
      },
    },
    {
      event: 'completed',
      data: {
        message: baseMessage({id: 't1', sender: 'assistant', status: 'complete', text: 'ok'}),
        committed: true,
      },
    },
    {event: 'done', data: {}},
  ];

  // Also test terminal attach replay ordering: input -> steer_state -> usage -> completed -> done.
  const terminalAttachEvents = [
    {event: 'run', data: {turn_id: 't-term', started_at: '2026-01-01T00:00:00Z', status: 'completed'}},
    {event: 'input', data: {turn_id: 't-term', has_message: true, message_id: 'session-user-o10', client_message_id: 'c-term'}},
    {event: 'steer_state', data: {turn_id: 't-term', persisted_through: 3, closed: true, last: {has_message: true, message_id: 'session-user-o12', client_message_id: 'c-s3', sequence: 3}}},
    {event: 'usage', data: {usage: {completed_responses: 1, responses_with_usage: 1, turn_count: 1, history_partial: false}}},
    {event: 'completed', data: {message: baseMessage({id: 't-term', sender: 'assistant', status: 'complete', text: 'replayed'}), committed: true}},
    {event: 'done', data: {}},
  ];

  responses.push(streamResponse(events), streamResponse(terminalAttachEvents));

  const inputs = [];
  const steers = [];
  const states = [];
  const drops = [];
  const runResult = await streamSessionRun('s1', 'hi', {
    onInputAccepted: ev => inputs.push(ev),
    onSteer: ev => steers.push(ev),
    onSteerState: ev => states.push(ev),
    onSteerDropped: ev => drops.push(ev),
  });
  assert.equal(runResult.message?.text, 'ok');

  assert.deepEqual(inputs, [
    {turn_id: 't1', has_message: true, message_id: 'session-user-o1', client_message_id: 'cli-init'},
    {turn_id: 't1', has_message: false},
  ]);
  assert.equal('message_id' in inputs[1], false);
  assert.equal('client_message_id' in inputs[1], false);

  assert.deepEqual(steers, [
    {turn_id: 't1', items: [{type: 'message', role: 'user', content: 'legacy'}]},
    {
      turn_id: 't1',
      items: [{type: 'message', role: 'user', content: 'new'}],
      has_message: true,
      message_id: 'session-user-o2',
      client_message_id: 'cli-s1',
      sequence: Number.MAX_SAFE_INTEGER,
      persisted_through: Number.MAX_SAFE_INTEGER,
    },
    {
      turn_id: 't1',
      items: [],
      client_message_id: 'cli-s0',
      sequence: 1,
    },
  ]);
  assert.equal('has_message' in steers[0], false);
  assert.equal('persisted_through' in steers[2], false);
  assert.equal('message_id' in steers[2], false);

  assert.deepEqual(states, [
    {turn_id: 't1', persisted_through: 0, closed: false},
    {turn_id: 't1', persisted_through: 5, closed: true},
    {turn_id: 't1', last: {has_message: true, message_id: 'session-user-o4', client_message_id: 'cli-s4'}},
  ]);
  assert.equal('last' in states[1], false);
  assert.equal('persisted_through' in states[2], false);
  assert.equal('closed' in states[2], false);
  assert.equal('sequence' in states[2].last, false);

  assert.deepEqual(drops, [
    {turn_id: 't1', inputs: [{type: 'message', role: 'user', content: 'legacy-drop'}]},
    {
      turn_id: 't1',
      inputs: ['in-0', 'in-1', 'in-2', 'in-3'],
      messages: [
        {client_message_id: 'c0', sequence: 1, write_failed: false},
        {},
        {client_message_id: 'c2', write_failed: true},
        {client_message_id: 'c3'},
      ],
    },
  ]);
  assert.equal('messages' in drops[0], false);
  assert.equal('write_failed' in drops[1].messages[1], false);
  assert.equal('write_failed' in drops[1].messages[3], false);
  assert.equal('sequence' in drops[1].messages[2], false);

  const attachOrder = [];
  const attachResult = await attachSessionRun('s1', {
    onRun: r => attachOrder.push(`run:${r.turn_id}`),
    onInputAccepted: ev => attachOrder.push(`input:${ev.client_message_id}:${ev.message_id}`),
    onSteerState: ev => attachOrder.push(`steer_state:${ev.persisted_through}:${ev.closed}:${ev.last?.sequence}`),
    onUsage: () => attachOrder.push('usage'),
    onCompleted: m => attachOrder.push(`completed:${m.id}`),
  });
  assert.equal(attachResult.message?.text, 'replayed');
  assert.deepEqual(attachOrder, [
    'run:t-term',
    'input:c-term:session-user-o10',
    'steer_state:3:true:3',
    'usage',
    'completed:t-term',
  ]);
});

test('SSE ui.delta and ui.part preserve sanitized annotations through messagePatch until a full replacement frame omits responseIds', async () => {
  requests.length = 0;
  responses.length = 0;

  const initial = baseMessage({
    id: 'turn-patch',
    sender: 'assistant',
    status: 'streaming',
    text: 'hi',
    parts: [{type: 'text', text: 'hi'}],
    ui: {turnId: 'turn-patch'},
    settings: {version: 1, scope: 'requested', mode: 'normal', reasoning: {effort: 'medium'}, model_ref: 'secret'},
    responseIds: ['resp-a'],
  });
  const replacedFull = baseMessage({
    id: 'turn-patch',
    sender: 'assistant',
    status: 'streaming',
    text: 'hi there!',
    parts: [{type: 'text', text: 'hi there!'}],
    ui: {turnId: 'turn-patch'},
  });
  const doneMsg = baseMessage({
    id: 'turn-patch',
    sender: 'assistant',
    status: 'complete',
    text: 'hi there!',
    parts: [{type: 'text', text: 'hi there!'}],
    ui: {turnId: 'turn-patch'},
    responseIds: ['resp-a', 'resp-b'],
  });

  responses.push(
    streamResponse([
      {event: 'run', data: {turn_id: 'turn-patch', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
      {event: 'ui.message', data: {message: initial}},
      {event: 'ui.delta', data: {id: 'turn-patch', index: 0, append: ' there'}},
      {event: 'ui.part', data: {id: 'turn-patch', index: 0, part: {type: 'text', text: 'hi there!'}}},
      {event: 'ui.message', data: {message: replacedFull}},
      {event: 'completed', data: {message: doneMsg, committed: true}},
      {event: 'done', data: {}},
    ]),
  );

  let current;
  const snapshots = [];
  await streamSessionRun('s1', 'hi', {
    onMessage: msg => {
      current = msg;
      snapshots.push(msg);
    },
    onDelta: (id, index, append) => {
      assert.equal(id, current.id);
      current = applyPartDelta(current, index, append);
      snapshots.push(current);
    },
    onPart: (id, index, part) => {
      assert.equal(id, current.id);
      current = applyPart(current, index, part);
      snapshots.push(current);
    },
  });

  assert.equal(snapshots.length, 4);
  assert.deepEqual(snapshots[1].responseIds, ['resp-a']);
  assert.equal('model_ref' in snapshots[1].settings, false);
  assert.deepEqual(snapshots[2].responseIds, ['resp-a']);
  assert.deepEqual(snapshots[2].settings, {version: 1, scope: 'requested', mode: 'normal', reasoning: {effort: 'medium'}});
  assert.equal('responseIds' in snapshots[3], false);
  assert.equal('settings' in snapshots[3], false);
  assert.deepEqual(current.responseIds, undefined);
});

test('input event with missing or non-boolean has_message never trusts message_id', async () => {
  requests.length = 0;
  responses.length = 0;
  responses.push(
    streamResponse([
      {event: 'run', data: {turn_id: 't-partial', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
      {event: 'input', data: {turn_id: 't-partial', message_id: 'session-user-o5', client_message_id: 'tok-ok'}},
      {event: 'input', data: {turn_id: 't-partial', has_message: 'true', message_id: 'session-user-o6'}},
      {event: 'done', data: {}},
    ]),
  );

  const seen = [];
  await attachSessionRun('s1', {onInputAccepted: ev => seen.push(ev)});
  assert.deepEqual(seen, [
    {turn_id: 't-partial', client_message_id: 'tok-ok'},
    {turn_id: 't-partial'},
  ]);
  assert.equal('has_message' in seen[0], false);
  assert.equal('message_id' in seen[0], false);
  assert.equal('has_message' in seen[1], false);
  assert.equal('message_id' in seen[1], false);
});

const primary = (extra = {}) => ({version: 1, scope: 'prepared_primary', provider: 'openai', model: 'qwen3:30b-a3b', ...extra});

test('canonical settings keep an admitted provider/model pair on user rows only, atomically', () => {
  const user = overrides => sanitizeMessageAnnotations(baseMessage({sender: 'user', settings: primary(overrides)})).settings;
  assert.deepEqual(user(), {version: 1, scope: 'prepared_primary', provider: 'openai', model: 'qwen3:30b-a3b'});
  assert.equal(user({model: 'org/team/m+1.2_x:tag'}).model, 'org/team/m+1.2_x:tag');
  assert.equal(user({provider: 'a'.repeat(64)}).provider, 'a'.repeat(64));
  assert.equal(user({model: 'a'.repeat(256)}).model, 'a'.repeat(256));
  // Effort: bounded token kept (including none); bad effort omitted alone.
  assert.deepEqual(user({reasoning: {effort: 'none'}, mode: 'plan'}).reasoning, {effort: 'none'});
  assert.equal(user({reasoning: {effort: 'x'.repeat(64)}}).reasoning.effort, 'x'.repeat(64));
  for (const bad of ['x'.repeat(65), 'a b', 'é', 'a/b']) {
    const got = user({reasoning: {effort: bad}, mode: 'plan'});
    assert.equal('reasoning' in got, false, bad);
    assert.equal(got.model, 'qwen3:30b-a3b');
    assert.equal(got.mode, 'plan');
  }
  // Invalid or partial pair is dropped as a pair; scope, mode and legacy effort survive.
  const badModels = ['a'.repeat(257), '/abs', 'a//b', 'a/./b', 'a/../b', 'a/', 'C:/x', 'a:/x', 'FILE:x', 'Http:x', 'https:x', '-x', 'a b', 'é', ''];
  for (const model of badModels) {
    const got = user({model, mode: 'plan', reasoning: {effort: 'x'.repeat(65)}});
    assert.equal('provider' in got || 'model' in got, false, model);
    assert.deepEqual(got, {version: 1, scope: 'prepared_primary', mode: 'plan', reasoning: {effort: 'x'.repeat(65)}});
  }
  for (const provider of ['a'.repeat(65), '', '-a', 'a/b', 'a b', 'é', 5]) {
    assert.equal('provider' in user({provider}), false, String(provider));
    assert.equal('model' in user({provider}), false);
  }
  assert.equal('model' in sanitizeMessageAnnotations(baseMessage({settings: {...primary(), model: undefined}})).settings, false);
  assert.equal('provider' in user({provider: undefined}), false);
  // Wrong scope and non-user roles never carry the pair.
  assert.equal('model' in user({scope: 'requested'}), false);
  for (const sender of ['assistant', 'system', undefined]) {
    const got = sanitizeMessageAnnotations(baseMessage({sender, settings: primary({reasoning: {effort: 'x'.repeat(65)}})})).settings;
    assert.deepEqual(got, {version: 1, scope: 'prepared_primary', reasoning: {effort: 'x'.repeat(65)}});
  }
  // Private fields are still withheld.
  const leaked = user({model_ref: 'secret', profile: 'p', reasoning: {effort: 'high', provider: 'x'}});
  assert.deepEqual(Object.keys(leaked).sort(), ['model', 'provider', 'reasoning', 'scope', 'version']);
  assert.deepEqual(leaked.reasoning, {effort: 'high'});
});

test('input markers carry the admitted pair through stream and replay, and drop it without proof', async () => {
  const okSettings = {...ADMITTED_PRIMARY_SETTINGS, reasoning: {...ADMITTED_PRIMARY_SETTINGS.reasoning}, model_ref: 'secret'};
  const events = () => [
    {event: 'run', data: {turn_id: 't-set', started_at: '2026-01-01T00:00:00Z', status: 'running'}},
    {event: 'input', data: {turn_id: 't-set', has_message: true, message_id: 'session-user-o1', client_message_id: 'tok', settings: okSettings}},
    {event: 'input', data: {turn_id: 't-set', has_message: false, message_id: 'session-user-o2', settings: primary()}},
    {event: 'input', data: {turn_id: 't-set', has_message: true, settings: primary()}},
    {event: 'input', data: {turn_id: 't-set', message_id: 'session-user-o3', settings: primary()}},
    {event: 'input', data: {turn_id: 't-set', has_message: true, message_id: 'session-user-o4', settings: primary({model: 'file:x'})}},
    {event: 'input', data: {turn_id: 't-set', has_message: true, message_id: 'session-user-o5', settings: primary({scope: 'requested'})}},
    {event: 'input', data: {turn_id: 't-set', has_message: true, message_id: 'session-user-o6', settings: {version: 1, scope: 'prepared_primary', model: 'm'}}},
    {event: 'input', data: {turn_id: 't-set', has_message: true, message_id: 'session-user-o7', settings: primary({reasoning: {effort: 'x'.repeat(65)}})}},
    {event: 'input', data: {turn_id: 't-set', has_message: true, message_id: 'session-user-o8', settings: 'bad'}},
    {event: 'done', data: {}},
  ];
  const expected = [
    {turn_id: 't-set', has_message: true, message_id: 'session-user-o1', client_message_id: 'tok',
      settings: ADMITTED_PRIMARY_SETTINGS},
    {turn_id: 't-set', has_message: false},
    {turn_id: 't-set', has_message: true},
    {turn_id: 't-set'},
    {turn_id: 't-set', has_message: true, message_id: 'session-user-o4'},
    {turn_id: 't-set', has_message: true, message_id: 'session-user-o5'},
    {turn_id: 't-set', has_message: true, message_id: 'session-user-o6'},
    {turn_id: 't-set', has_message: true, message_id: 'session-user-o7',
      settings: {version: 1, scope: 'prepared_primary', provider: 'openai', model: 'qwen3:30b-a3b'}},
    {turn_id: 't-set', has_message: true, message_id: 'session-user-o8'},
  ];
  requests.length = 0;
  responses.length = 0;
  responses.push(streamResponse(events()), streamResponse(events()));
  const streamed = [];
  await streamSessionRun('s1', 'hi', {onInputAccepted: ev => streamed.push(ev)});
  const attached = [];
  await attachSessionRun('s1', {onInputAccepted: ev => attached.push(ev)});
  assert.deepEqual(streamed, expected);
  assert.deepEqual(attached, expected);
  assert.equal('model_ref' in streamed[0].settings, false);
});
