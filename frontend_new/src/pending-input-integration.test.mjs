import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {historyDisplay} from './message-history-display.ts';
import {after, test} from 'node:test';

// Step 16 behavioral suite. Every scenario drives the production seams App consumes:
// `createTranscriptLifecycle` (sole owner of attempts, frontiers and pending bookkeeping, with its
// `onPendingInputs` presentation ops), `executeTranscriptSnapshot` with deferred fetches, the pure
// presentation updaters and render merge, `sendOwnedSteer` (both App steer POST boundaries) and the real
// api.ts request functions over a mocked fetch. React updaters are queued and run only on `flushReact`,
// so delayed React publication is exercised explicitly. Source assertions at the end are supplementary.

const originalFetch = globalThis.fetch;
const requests = [];
const responses = [];
globalThis.fetch = async (input, init = {}) => {
  requests.push({url: String(input), method: init.method ?? 'GET', body: init.body});
  const response = responses.shift();
  assert.ok(response, 'unexpected API request');
  return typeof response === 'function' ? response(init) : response;
};
after(() => {
  globalThis.fetch = originalFetch;
});

const {
  RunStartRejectedError,
  RunTerminalError,
  WaitRequestError,
  attachSessionRun,
  runStreamFailureTerminal,
  steerSessionRun,
  stopSessionRun,
  streamSessionRun,
} = await import('./api.ts');
const {
  absenceConfirmsEstablishedRun,
  captureEstablishedRun,
  createTranscriptLifecycle,
  executeTranscriptSnapshot,
  noteDetachedRunTerminal,
  planQuietStreamTerminals,
  planServerEndConfirmations,
  runOwnedViewOperation,
  settleRunCleanup,
  settledSubmitServerEnded,
} = await import('./transcript-lifecycle.ts');
const {sanitizeMessageAnnotations} = await import('./message-annotations.ts');
const {loadTranscriptRowRenderer} = await import('./transcript-row-render.mjs');
const rowRenderer = await loadTranscriptRowRenderer();
after(() => rowRenderer.close());
const {default: appConfig} = await import('./config.json', {with: {type: 'json'}});
const {stopRunAfterConfirmation} = await import('./stop-run.ts');
const {isRunOutcomeUnknown} = await import('./activity-notifications.ts');
const {
  EMPTY_PENDING_PRESENTATION,
  applyPendingPresentationOp,
  createPendingInputAction,
  createPublicationDecision,
  mergePendingOverlays,
  pendingAnchorFor,
  pendingDispositionNotice,
  sendOwnedSteer,
} = await import('./pending-input-integration.ts');

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return {promise, resolve, reject};
}

const settle = () => new Promise(resolve => setImmediate(resolve));

function sse(event, data) {
  return `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
}

function streamResponse(events) {
  return new Response(events.map(({event, data}) => sse(event, data)).join(''), {
    headers: {'Content-Type': 'text/event-stream'},
  });
}

const userRow = (id, text, ui) => ({id, sender: 'user', text, timestamp: 't', ...(ui === undefined ? {} : {ui})});
const replyRow = (id, text) => ({id, sender: 'assistant', text, timestamp: 't', status: 'complete'});
const ok = messages => ({kind: 'ok', value: {messages}, etag: undefined});

let uuidSeed = 0;
const fixedUuid = () => `00000000-0000-4000-8000-${String(++uuidSeed).padStart(12, '0')}`;

/** App's state around one lifecycle: queued React updaters, the commit seam and the creation seams. */
function createAppHarness(viewKeys) {
  const retained = new Set(viewKeys);
  const etags = new Map();
  const refreshes = [];
  const queue = [];
  const react = {threads: {}, presentation: EMPTY_PENDING_PRESENTATION};
  const lifecycle = createTranscriptLifecycle({
    etags,
    isViewRetained: key => retained.has(key),
    onRequestRefresh: key => refreshes.push(key),
    onPendingInputs: op =>
      queue.push(() => {
        react.presentation = applyPendingPresentationOp(react.presentation, op);
      }),
  });
  const setThreads = updater =>
    queue.push(() => {
      react.threads = updater(react.threads);
    });
  const flushReact = () => {
    while (queue.length > 0) {
      queue.shift()();
    }
  };
  /** What the pane renders for the view (canonical rows plus overlays), as `sender:text`. */
  const rendered = viewKey =>
    mergePendingOverlays(react.threads[viewKey] ?? [], react.presentation[viewKey]).map(
      message => `${message.sender}:${message.text}`,
    );
  // App's commitSnapshot, pending part: one shared decision for the threads write and the overlay pruning.
  const snapshot = (viewKey, fetchDef, options = {}) =>
    executeTranscriptSnapshot({
      lifecycle,
      viewKey,
      isCancelled: options.isCancelled ?? (() => false),
      fetchSnapshot: () => fetchDef.promise,
      prepareHistory: options.prepareHistory ?? (async () => ({ok: true})),
      commitSnapshot: (value, applyResult, ticket) => {
        const messages = value.messages ?? [];
        const isPublished = createPublicationDecision(() => lifecycle.isAppliedSnapshotCurrent(ticket));
        setThreads(current => (isPublished() ? {...current, [viewKey]: messages} : current));
        lifecycle.reconcilePendingSnapshot(ticket, applyResult, messages, isPublished);
      },
    });
  // App's submitMessage creation boundary.
  const submit = (viewKey, text, action = createPendingInputAction({randomUUID: fixedUuid})) => {
    const {attemptId} = lifecycle.beginRunAttempt(viewKey, {kind: 'submit'});
    lifecycle.enqueuePendingInput(viewKey, attemptId, {
      origin: 'initiating',
      localId: action.localId,
      message: {id: action.localId, sender: 'user', text, timestamp: 't'},
      ...(action.clientMessageId === undefined ? {} : {clientMessageId: action.clientMessageId}),
      anchor: pendingAnchorFor(react.threads[viewKey]),
    });
    return {attemptId, action};
  };
  // App's sendSteerForView.
  const steer = (viewKey, text, send) =>
    sendOwnedSteer({
      lifecycle,
      viewKey,
      text,
      timestamp: 't',
      anchor: pendingAnchorFor(react.threads[viewKey]),
      send,
      isDefinitiveRejection: error => error instanceof WaitRequestError,
      onUntracked: () => refreshes.push(`untracked:${viewKey}`),
    });
  const tokenOf = (viewKey, text) =>
    lifecycle.getPendingInputs(viewKey)?.entries.find(entry => entry.message.text === text)?.clientMessageId;
  return {lifecycle, react, queue, flushReact, setThreads, rendered, snapshot, submit, steer, refreshes, retained, etags, tokenOf};
}

test('initiating action: real start options carry the one token; pre-marker snapshots cannot acknowledge; metadata on/off/corrupt reconcile by exact id without duplicates', async () => {
  for (const ui of [
    {turnId: 'turn-1', clientMessageId: 'from-row', kind: 'user'},
    undefined,
    {turnId: 7, kind: 'not-a-kind', clientMessageId: '\u0000'},
  ]) {
    const app = createAppHarness(['root:s1']);
    const view = 'root:s1';
    app.setThreads(() => ({[view]: [userRow('session-user-o0', 'earlier'), replyRow('r0', 'earlier reply')]}));
    app.flushReact();

    // A snapshot begun before the submit can never apply.
    const preSubmit = deferred();
    const preSubmitRun = app.snapshot(view, preSubmit);
    const {attemptId, action} = app.submit(view, 'hello');
    assert.equal(typeof action.clientMessageId, 'string');
    app.flushReact();
    assert.deepEqual(app.rendered(view), ['user:earlier', 'assistant:earlier reply', 'user:hello']);

    // The real start request carries that token once; the stream's markers go to the same lifecycle.
    requests.length = 0;
    responses.push(
      streamResponse([
        {event: 'run', data: {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00.000Z', status: 'running'}},
        {event: 'input', data: {turn_id: 'turn-1', has_message: true, message_id: 'session-user-o9', client_message_id: action.clientMessageId}},
        {event: 'ui.message', data: {message: replyRow('turn-1', 'answer')}},
        {event: 'completed', data: {message: replyRow('turn-1', 'answer'), committed: true}},
        {event: 'done', data: {}},
      ]),
    );
    const preMarker = deferred();
    let preMarkerRun;
    await streamSessionRun('root', 'hello', {
      clientMessageId: action.clientMessageId,
      onRun: run => {
        app.lifecycle.bindRunTurnId(view, attemptId, run.turn_id);
        // Begun after the submit but before the acceptance marker.
        preMarkerRun = app.snapshot(view, preMarker);
      },
      onInputAccepted: event => app.lifecycle.noteInputAccepted(view, attemptId, event),
    });
    assert.equal(requests.length, 1);
    assert.equal(JSON.parse(requests[0].body).client_message_id, action.clientMessageId);
    assert.ok(app.refreshes.includes(view), 'the marker requests the view refresh');

    const persisted = [
      userRow('session-user-o0', 'earlier'),
      replyRow('r0', 'earlier reply'),
      userRow('session-user-o9', 'hello', ui),
    ];
    preSubmit.resolve(ok(persisted));
    preMarker.resolve(ok(persisted));
    assert.deepEqual(await preSubmitRun, {applied: false});
    assert.deepEqual(await preMarkerRun, {applied: false});
    app.flushReact();
    assert.deepEqual(app.rendered(view), ['user:earlier', 'assistant:earlier reply', 'user:hello']);
    assert.equal(app.lifecycle.getPendingInputs(view).entries.length, 1);

    // Begun after the marker: the exact persisted id reconciles whatever the row's metadata says.
    const postMarker = deferred();
    const postRun = app.snapshot(view, postMarker);
    postMarker.resolve(ok(persisted));
    assert.equal((await postRun).applied, true);
    app.flushReact();
    assert.deepEqual(app.rendered(view), ['user:earlier', 'assistant:earlier reply', 'user:hello']);
    assert.equal(app.lifecycle.getPendingInputs(view).entries.length, 0);
    assert.equal(app.react.presentation[view], undefined);

    // Repeated refreshes never bring a second copy back.
    for (let index = 0; index < 3; index += 1) {
      const again = deferred();
      const againRun = app.snapshot(view, again);
      again.resolve(ok(persisted));
      await againRun;
      app.flushReact();
    }
    assert.deepEqual(app.rendered(view), ['user:earlier', 'assistant:earlier reply', 'user:hello']);
  }
});

test('equal-text local actions never share ids or tokens, and a missing random source still sends', () => {
  const first = createPendingInputAction();
  const second = createPendingInputAction();
  assert.notEqual(first.localId, second.localId);
  assert.notEqual(first.clientMessageId, second.clientMessageId);
  assert.ok(first.clientMessageId.length <= 128);
  const noCrypto = createPendingInputAction({randomUUID: undefined});
  assert.equal(noCrypto.clientMessageId, undefined);
  assert.match(noCrypto.localId, /^local-input-\d+$/);
  const throwing = createPendingInputAction({
    randomUUID: () => {
      throw new Error('no entropy');
    },
  });
  assert.equal(throwing.clientMessageId, undefined);
  const invalid = createPendingInputAction({randomUUID: () => 'é'.repeat(4)});
  assert.equal(invalid.clientMessageId, undefined);

  // Without a token the action is still created and rendered, and only exact evidence can retire it.
  const app = createAppHarness(['root:s1']);
  const {attemptId} = app.submit('root:s1', 'no token', noCrypto);
  app.flushReact();
  assert.deepEqual(app.rendered('root:s1'), ['user:no token']);
  assert.equal(app.lifecycle.getPendingInputs('root:s1').entries[0].clientMessageId, undefined);
  assert.equal(app.lifecycle.getPendingInputs('root:s1').attemptId, attemptId);
});

test('two equal-text steers in two views: HTTP-before-SSE, SSE-before-HTTP, replay, paired final closure and write_failed', async () => {
  const app = createAppHarness(['root:s1', 'root:s1@other']);
  const viewA = 'root:s1';
  const viewB = 'root:s1@other';
  const attemptA = app.lifecycle.beginRunAttempt(viewA, {kind: 'attach', turnId: 'turn-A'}).attemptId;
  const attemptB = app.lifecycle.beginRunAttempt(viewB, {kind: 'attach', turnId: 'turn-B'}).attemptId;

  // A1: HTTP 202 first, then the SSE append evidence.
  const postA1 = deferred();
  const sentTokens = [];
  const a1 = app.steer(viewA, 'same', token => {
    sentTokens.push(token);
    return postA1.promise;
  });
  // A2: same text, same clock; its SSE evidence arrives before its HTTP 202.
  const postA2 = deferred();
  const a2 = app.steer(viewA, 'same', token => {
    sentTokens.push(token);
    return postA2.promise;
  });
  // B: same text in another view/profile.
  const postB = deferred();
  const b = app.steer(viewB, 'same', () => postB.promise);
  app.flushReact();
  assert.deepEqual(app.rendered(viewA), ['user:same', 'user:same']);
  assert.deepEqual(app.rendered(viewB), ['user:same']);
  const [entryA1, entryA2] = app.lifecycle.getPendingInputs(viewA).entries;
  assert.notEqual(entryA1.localId, entryA2.localId);
  assert.notEqual(entryA1.clientMessageId, entryA2.clientMessageId);
  assert.deepEqual(sentTokens, [entryA1.clientMessageId, entryA2.clientMessageId]);

  postA1.resolve({turn_id: 'turn-A', pending: 1, sequence: 1});
  await a1;
  assert.equal(app.lifecycle.getPendingInputs(viewA).entries[0].sequence, 1);
  app.lifecycle.noteSteer(viewA, attemptA, {
    turn_id: 'turn-A', sequence: 1, has_message: true, message_id: 'session-user-o20',
    client_message_id: entryA1.clientMessageId, persisted_through: 1,
  });
  app.lifecycle.noteSteer(viewA, attemptA, {
    turn_id: 'turn-A', sequence: 2, has_message: true, message_id: 'session-user-o30',
    client_message_id: entryA2.clientMessageId, persisted_through: 2,
  });
  postA2.resolve({turn_id: 'turn-A', pending: 1, sequence: 2});
  await a2;
  const joined = app.lifecycle.getPendingInputs(viewA).entries[1];
  assert.equal(joined.sequence, 2);
  assert.equal(joined.persistedMessageId, 'session-user-o30');

  // Duplicate and older replays do not advance the generation or starve the post-marker snapshot.
  const generation = app.lifecycle.getViewState(viewA).snapshotGeneration;
  app.lifecycle.noteSteerState(viewA, attemptA, {turn_id: 'turn-A', persisted_through: 1, last: {sequence: 1, has_message: true, message_id: 'session-user-o20'}});
  app.lifecycle.noteSteer(viewA, attemptA, {
    turn_id: 'turn-A', sequence: 2, has_message: true, message_id: 'session-user-o30',
    client_message_id: entryA2.clientMessageId, persisted_through: 2,
  });
  assert.equal(app.lifecycle.getViewState(viewA).snapshotGeneration, generation);

  // Wrong owner: view B's events never touch view A and vice versa.
  app.lifecycle.noteSteerState(viewA, attemptA, {turn_id: 'turn-B', closed: true, persisted_through: 0});
  app.lifecycle.noteSteer(viewB, attemptB, {turn_id: 'turn-A', sequence: 1, has_message: true, message_id: 'x', persisted_through: 1});
  assert.equal(app.lifecycle.getPendingInputs(viewA).steerClosed, false);
  assert.equal(app.lifecycle.getPendingInputs(viewB).entries[0].provenPersisted, false);

  const snapshotA = deferred();
  const runA = app.snapshot(viewA, snapshotA);
  snapshotA.resolve(ok([userRow('session-user-o20', 'same'), replyRow('r1', 'reply'), userRow('session-user-o30', 'same')]));
  assert.equal((await runA).applied, true);
  app.flushReact();
  assert.deepEqual(app.rendered(viewA), ['user:same', 'assistant:reply', 'user:same']);
  assert.equal(app.lifecycle.getPendingInputs(viewA).entries.length, 0);
  assert.deepEqual(app.rendered(viewB), ['user:same']);

  // No resurrection: replays of the retired actions create nothing.
  app.lifecycle.noteSteer(viewA, attemptA, {
    turn_id: 'turn-A', sequence: 1, has_message: true, message_id: 'session-user-o20',
    client_message_id: entryA1.clientMessageId, persisted_through: 2,
  });
  app.lifecycle.recordSteerEnqueued(viewA, attemptA, entryA1.localId, 1);
  app.flushReact();
  assert.deepEqual(app.rendered(viewA), ['user:same', 'assistant:reply', 'user:same']);

  // write_failed in view B is a structured negative outcome, removed at once and noticed.
  postB.resolve({turn_id: 'turn-B', pending: 1, sequence: 1});
  await b;
  const tokenB = app.lifecycle.getPendingInputs(viewB).entries[0].clientMessageId;
  const writeFailed = app.lifecycle.noteSteerDropped(viewB, attemptB, {
    turn_id: 'turn-B', messages: [{client_message_id: tokenB, sequence: 1, write_failed: true}],
  });
  assert.equal(writeFailed.length, 1);
  assert.equal(writeFailed[0].outcome, 'write_failed');
  assert.equal(pendingDispositionNotice(writeFailed[0]).title, 'Steering message not saved');
  app.flushReact();
  assert.deepEqual(app.rendered(viewB), []);

  // Paired final closure drops an unsaved suffix; a watermark-less close alone does not.
  const postA3 = deferred();
  const a3 = app.steer(viewA, 'late', () => postA3.promise);
  postA3.resolve({turn_id: 'turn-A', pending: 1, sequence: 3});
  await a3;
  assert.deepEqual(app.lifecycle.noteSteerState(viewA, attemptA, {turn_id: 'turn-A', closed: true}), []);
  app.flushReact();
  assert.deepEqual(app.rendered(viewA).at(-1), 'user:late');
  const dropped = app.lifecycle.noteSteerState(viewA, attemptA, {turn_id: 'turn-A', closed: true, persisted_through: 2});
  assert.equal(dropped.length, 1);
  assert.equal(dropped[0].outcome, 'dropped');
  assert.equal(dropped[0].writeFailed, undefined);
  assert.equal(pendingDispositionNotice(dropped[0]).title, 'Steering message not used');
  app.flushReact();
  assert.deepEqual(app.rendered(viewA), ['user:same', 'assistant:reply', 'user:same']);
});

test('both steer POST boundaries: real request token and sequence, rejection retires the bubble before the follow-up, ambiguous failure keeps it, stale results are ignored', async () => {
  const app = createAppHarness(['root:s1']);
  const view = 'root:s1';
  const attemptId = app.lifecycle.beginRunAttempt(view, {kind: 'attach', turnId: 'turn-1'}).attemptId;

  // The real steer request carries the action's token and its 202 sequence is recorded (queued only).
  requests.length = 0;
  responses.push(Response.json({steer: {turn_id: 'turn-1', pending: 1, sequence: 4}}, {status: 202}));
  const sent = await app.steer(view, 'go left', token => steerSessionRun('root', 'go left', undefined, undefined, token));
  const entry = app.lifecycle.getPendingInputs(view).entries[0];
  assert.equal(JSON.parse(requests[0].body).client_message_id, entry.clientMessageId);
  assert.equal(entry.sequence, 4);
  assert.equal(entry.provenPersisted, false);
  assert.deepEqual(sent.dispositions, []);

  // 409 (the run is gone): the bubble is retired before the error reaches the caller, which then starts
  // the follow-up turn exactly like App's fallback — one bubble, not two.
  responses.push(Response.json({error: 'no run'}, {status: 409}));
  await app.steer(view, 'follow me', token => steerSessionRun('root', 'follow me', undefined, undefined, token)).catch(error => {
    assert.ok(error instanceof WaitRequestError);
    assert.equal(error.status, 409);
    assert.equal(app.lifecycle.getPendingInputs(view).entries.some(item => item.message.text === 'follow me'), false);
    app.submit(view, 'follow me');
  });
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:follow me']);

  // An ambiguous failure (timeout/network) keeps the bubble pending.
  const followAttempt = app.lifecycle.getViewState(view).activeAttempt.attemptId;
  app.lifecycle.bindRunTurnId(view, followAttempt, 'turn-2');
  await app.steer(view, 'maybe', () => Promise.reject(new DOMException('timed out', 'TimeoutError'))).catch(() => {});
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:follow me', 'user:maybe']);

  // Late 202 and late rejection after the view was reset touch nothing (no resurrection).
  const late202 = deferred();
  const lateReject = deferred();
  const lateOk = app.steer(view, 'late ok', () => late202.promise);
  const lateErr = app.steer(view, 'late err', () => lateReject.promise).catch(() => {});
  app.lifecycle.resetView(view);
  app.flushReact();
  assert.deepEqual(app.rendered(view), []);
  const replacement = app.submit(view, 'replacement');
  late202.resolve({turn_id: 'turn-2', pending: 1, sequence: 1});
  lateReject.reject(new WaitRequestError(404, 'gone'));
  await lateOk;
  await lateErr;
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:replacement']);
  assert.equal(app.lifecycle.getPendingInputs(view).attemptId, replacement.attemptId);
  assert.equal(app.lifecycle.getPendingInputs(view).entries.length, 1);

  // Without an owned non-terminal attempt the request goes out as before, untracked, and refreshes.
  const plain = createAppHarness(['root:s2']);
  let token = 'unset';
  await plain.steer('root:s2', 'untracked', value => {
    token = value;
    return Promise.resolve({turn_id: 'turn-9', pending: 1, sequence: 1});
  });
  assert.equal(token, undefined);
  assert.deepEqual(plain.refreshes, ['untracked:root:s2']);
  plain.flushReact();
  assert.deepEqual(plain.rendered('root:s2'), []);
  // Same once the owned attempt has its terminal: no new bubble joins a finished run.
  plain.lifecycle.beginRunAttempt('root:s2', {kind: 'attach', turnId: 'turn-9'});
  plain.lifecycle.noteRunTerminal('root:s2', undefined, {outcome: 'completed'});
  assert.equal(plain.lifecycle.steerableAttempt('root:s2'), undefined);
  void attemptId;
});

// T-030 Step 10: the admitted primary settings reach the owned initiating overlay through the lifecycle's
// presentation channel (`onPendingInputs` -> `applyPendingPresentationOp`), once and only for that overlay.
const PRIMARY = {version: 1, scope: 'prepared_primary', provider: 'ollama', model: 'qwen3:30b-a3b', reasoning: {effort: 'high'}, mode: 'plan'};
const OTHER_PRIMARY = {version: 1, scope: 'prepared_primary', provider: 'openai', model: 'gpt-5'};
const acceptance = (extra = {}) => ({turn_id: 'turn-1', has_message: true, message_id: 'session-user-o9', ...extra});
const overlayOf = (app, viewKey) => app.react.presentation[viewKey]?.items.filter(item => item.message.sender === 'user');
const pendingMessage = (messageId, text) => ({id: messageId, sender: 'user', text, timestamp: 't'});

test('initiating failure: only a definitive start rejection removes the bubble; provider failure, lost markers, disconnect and late failures do not', async () => {
  // A non-retryable start response is a typed rejection with the server's message.
  responses.push(Response.json({error: 'bad input'}, {status: 400}));
  await assert.rejects(streamSessionRun('root', 'x'), error => {
    assert.ok(error instanceof RunStartRejectedError);
    assert.equal(error.status, 400);
    assert.equal(error.message, 'bad input');
    return true;
  });
  // A failure reported by the run stream is not one.
  responses.push(
    streamResponse([
      {event: 'run', data: {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00.000Z', status: 'running'}},
      {event: 'error', data: {message: 'provider failed'}},
    ]),
  );
  await assert.rejects(streamSessionRun('root', 'x'), error => !(error instanceof RunStartRejectedError));

  // App's catch: the rejection removes the not-yet-proven bubble.
  const rejected = createAppHarness(['root:s1']);
  const first = rejected.submit('root:s1', 'refused');
  const disposition = rejected.lifecycle.failPendingInputRequest('root:s1', first.attemptId, first.action.localId, 'bad input');
  assert.equal(disposition.outcome, 'request_failed');
  assert.equal(pendingDispositionNotice(disposition), undefined);
  rejected.flushReact();
  assert.deepEqual(rejected.rendered('root:s1'), []);

  // Accepted, then the provider failed: a late request failure cannot remove a proven-persisted action;
  // the post-terminal snapshot reconciles it by its exact id.
  const accepted = createAppHarness(['root:s1']);
  const run = accepted.submit('root:s1', 'saved');
  accepted.lifecycle.bindRunTurnId('root:s1', run.attemptId, 'turn-1');
  // The exact marker admits the primary settings (the shared complete fixture), independent of any provider answer.
  accepted.lifecycle.noteInputAccepted('root:s1', run.attemptId, {
    turn_id: 'turn-1',
    has_message: true,
    message_id: 'session-user-o4',
    ...(run.action.clientMessageId === undefined ? {} : {client_message_id: run.action.clientMessageId}),
    settings: PRIMARY,
  });
  accepted.flushReact();
  assert.equal(overlayOf(accepted, 'root:s1').length, 1);
  assert.deepEqual(overlayOf(accepted, 'root:s1')[0].message.settings, PRIMARY, 'accepted: settings shown before any provider response');
  assert.equal(accepted.lifecycle.failPendingInputRequest('root:s1', run.attemptId, run.action.localId), undefined);
  accepted.lifecycle.noteRunTerminal('root:s1', run.attemptId, {outcome: 'failed'});
  accepted.flushReact();
  assert.deepEqual(accepted.rendered('root:s1'), ['user:saved'], 'the failure neither removes nor duplicates the row');
  assert.equal(overlayOf(accepted, 'root:s1').length, 1);
  assert.deepEqual(overlayOf(accepted, 'root:s1')[0].message.settings, PRIMARY, 'failed turn: the same single row keeps the accepted settings');
  const after = deferred();
  const afterRun = accepted.snapshot('root:s1', after);
  after.resolve(ok([{...userRow('session-user-o4', 'saved'), settings: PRIMARY}]));
  await afterRun;
  accepted.flushReact();
  assert.deepEqual(accepted.rendered('root:s1'), ['user:saved']);
  assert.equal(accepted.react.presentation['root:s1'], undefined, 'no overlay remains after the saved row is published');
  const handedOff = mergePendingOverlays(accepted.react.threads['root:s1'], accepted.react.presentation['root:s1']);
  assert.equal(handedOff.length, 1);
  assert.equal(handedOff[0].id, 'session-user-o4', 'the saved row, not the overlay');
  assert.deepEqual(handedOff[0].settings, PRIMARY, 'the saved row carries equivalent settings');

  // Old server (no markers at all): a terminal label alone, whatever it says, is no server-end evidence,
  // so a post-terminal snapshot does not take the bubble over (see the S16-R1 suite for real producers).
  for (const outcome of ['failed', 'completed', 'aborted', 'unknown']) {
    const legacy = createAppHarness(['root:s1']);
    const legacyRun = legacy.submit('root:s1', 'old server');
    legacy.lifecycle.bindRunTurnId('root:s1', legacyRun.attemptId, 'turn-1');
    // A pre-terminal snapshot (an attached-like refresh) keeps it: no evidence yet.
    const before = deferred();
    const beforeRun = legacy.snapshot('root:s1', before);
    before.resolve(ok([userRow('session-user-o2', 'old server')]));
    await beforeRun;
    legacy.flushReact();
    assert.deepEqual(legacy.rendered('root:s1'), ['user:old server', 'user:old server']);
    legacy.lifecycle.noteRunTerminal('root:s1', legacyRun.attemptId, {outcome});
    const terminal = deferred();
    const terminalRun = legacy.snapshot('root:s1', terminal);
    terminal.resolve(ok([userRow('session-user-o2', 'old server'), replyRow('r2', 'answer')]));
    await terminalRun;
    legacy.flushReact();
    assert.deepEqual(legacy.rendered('root:s1'), ['user:old server', 'assistant:answer', 'user:old server'], outcome);
    assert.equal(legacy.lifecycle.getPendingInputs('root:s1').entries.length, 1, outcome);
  }

  // Lost acceptance plus a disconnect: the server run may go on, so the bubble stays pending.
  const lost = createAppHarness(['root:s1']);
  const lostRun = lost.submit('root:s1', 'unknown fate');
  lost.lifecycle.bindRunTurnId('root:s1', lostRun.attemptId, 'turn-1');
  lost.lifecycle.noteRunTerminal('root:s1', lostRun.attemptId, {outcome: 'disconnected'});
  const disconnected = deferred();
  const disconnectedRun = lost.snapshot('root:s1', disconnected);
  disconnected.resolve(ok([]));
  await disconnectedRun;
  lost.flushReact();
  assert.deepEqual(lost.rendered('root:s1'), ['user:unknown fate']);
});

// S16-R1: terminal-only handoff of uncorrelated (old-server, no-marker) actions needs actual server-end
// evidence and a full snapshot begun after it. A local outcome label never supplies that evidence.
const VIEW = 'root:s1';
const oldServerRows = ui => [
  userRow('session-user-o2', 'question', ui),
  userRow('session-user-o3', 'steer', ui),
  replyRow('r2', 'answer'),
];
const BOTH_PENDING = ['user:question', 'user:steer'];
const APPENDED_AND_PENDING = ['user:question', 'user:steer', 'assistant:answer', 'user:question', 'user:steer'];
const CONVERGED = ['user:question', 'user:steer', 'assistant:answer'];
const UI_VARIANTS = [
  {turnId: 'turn-1', kind: 'user'},
  undefined,
  {turnId: 7, kind: 'not-a-kind', clientMessageId: '\u0000'},
];

/** A submitted initiating action bound to turn-1 plus one 202-enqueued steer; no persistence markers. */
async function startOldServerRun() {
  const app = createAppHarness([VIEW]);
  const run = app.submit(VIEW, 'question');
  app.lifecycle.bindRunTurnId(VIEW, run.attemptId, 'turn-1');
  const turns = new Map([[VIEW, 'turn-1']]);
  await app.steer(VIEW, 'steer', () => Promise.resolve({turn_id: 'turn-1', pending: 1, sequence: 1}));
  app.flushReact();
  assert.deepEqual(app.rendered(VIEW), BOTH_PENDING);
  return {app, run, turns};
}

const pendingCount = app => app.lifecycle.getPendingInputs(VIEW)?.entries.length ?? 0;

async function applySnapshot(app, messages) {
  const fetched = deferred();
  const running = app.snapshot(VIEW, fetched);
  fetched.resolve(ok(messages));
  const result = await running;
  app.flushReact();
  return result;
}

// App's run-stream settlement (submitMessage/attachToRun `.then`/`.catch`/`.finally`), lifecycle part:
// an attach (started from a server-listed turn) settles as the server's own ending; a submit uses
// `settledSubmitServerEnded` (idle counts only after an observed run frame on a bound attempt); a
// failure records `runStreamFailureTerminal(error)`.
async function settleAppRunStream(app, attemptId, promise, kind = 'attach') {
  let failure;
  await promise
    .then(result => {
      const serverEnded =
        kind === 'submit'
          ? settledSubmitServerEnded(result, app.lifecycle.getViewState(VIEW)?.activeAttempt?.turnId)
          : true;
      if (isRunOutcomeUnknown(result) || result.message === undefined) {
        app.lifecycle.noteRunTerminal(VIEW, attemptId, {outcome: 'unknown', retainPartialContent: true, serverEnded});
        return result;
      }
      app.lifecycle.noteRunTerminal(VIEW, attemptId, {
        outcome: 'completed',
        retainPartialContent: result.message.status === 'streaming',
        serverEnded,
      });
      return result;
    })
    .catch(error => {
      failure = error;
      app.lifecycle.noteRunTerminal(VIEW, attemptId, runStreamFailureTerminal(error));
    })
    .finally(() => {
      settleRunCleanup(app.lifecycle, {viewKey: VIEW, attemptId, controllerOwned: true, aborted: false});
    });
  return failure;
}

const runningOnServer = () => ({turn_id: 'turn-1', status: 'running', started_at: 'x'});

// App's stopRun: the established run is captured before the request is issued; the "no active run"
// answer is server-end evidence only if that same attempt and turn still own the view when it is consumed.
// `beforeReply` runs after the server answered and before App consumes the answer.
async function appStop(app, turns, answer, beforeReply = () => {}) {
  const establishedRun = captureEstablishedRun(app.lifecycle, VIEW);
  responses.push(async () => {
    const response = Response.json({stop: answer});
    await beforeReply();
    return response;
  });
  let accepted = false;
  const stopped = await stopRunAfterConfirmation(
    () => stopSessionRun('root'),
    () => {
      accepted = true;
      noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {outcome: 'aborted', retainPartialContent: true, serverEnded: false});
    },
  );
  if (!stopped && !accepted) {
    noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {
      outcome: 'unknown',
      retainPartialContent: true,
      serverEnded: absenceConfirmsEstablishedRun(app.lifecycle, VIEW, establishedRun),
    });
  }
  return {stopped, establishedRun};
}

test('S16-R1: local-only endings (detach, generic cleanup, accepted stop, attach HTTP failure, disconnect) keep uncorrelated actions through empty and appended snapshots until the server end is confirmed', async () => {
  const localOrigins = {
    // stopRun without a session reference: detachRun(view, {outcome: 'unknown', retainPartialContent: true}).
    'detach without session': ({app, turns}) =>
      assert.equal(noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {outcome: 'unknown', retainPartialContent: true}), true),
    'generic cleanup': ({app, run}) =>
      settleRunCleanup(app.lifecycle, {viewKey: VIEW, attemptId: run.attemptId, controllerOwned: true, aborted: false}),
    'generic aborted cleanup': ({app, run}) =>
      settleRunCleanup(app.lifecycle, {viewKey: VIEW, attemptId: run.attemptId, controllerOwned: true, aborted: true}),
    'accepted stop (server still cancelling)': async ({app, turns}) => {
      responses.push(Response.json({stop: {stopped: true, turn_id: 'turn-1'}}));
      const stopped = await stopRunAfterConfirmation(
        () => stopSessionRun('root'),
        // App: detachStoppedView('aborted', false).
        () => noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {outcome: 'aborted', retainPartialContent: true, serverEnded: false}),
      );
      assert.equal(stopped, true);
    },
    'attach HTTP failure': async ({app, run}) => {
      responses.push(Response.json({error: 'forbidden'}, {status: 403}));
      const failure = await settleAppRunStream(app, run.attemptId, attachSessionRun('root'));
      assert.equal(failure instanceof RunTerminalError, false);
      assert.equal(failure.message, 'forbidden');
      assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'failed');
    },
    disconnected: async ({app, run}) => {
      await settleAppRunStream(app, run.attemptId, Promise.reject(new Error('the run stream could not be restored: offline')));
      assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'disconnected');
    },
  };
  for (const [origin, end] of Object.entries(localOrigins)) {
    const context = await startOldServerRun();
    const {app} = context;
    await end(context);
    const terminal = app.lifecycle.getViewState(VIEW).lastTerminal;
    assert.equal(terminal.serverEndFrontier, undefined, origin);
    assert.deepEqual(app.lifecycle.unconfirmedServerEndTurns(), [[VIEW, 'turn-1']], origin);
    // The server keeps running: a same-turn running descriptor confirms nothing.
    assert.deepEqual(planServerEndConfirmations(app.lifecycle.unconfirmedServerEndTurns(), runningOnServer), [], origin);
    assert.deepEqual(planServerEndConfirmations(app.lifecycle.unconfirmedServerEndTurns(), () => undefined), [], origin);
    assert.deepEqual(
      planServerEndConfirmations(app.lifecycle.unconfirmedServerEndTurns(), () => ({turn_id: 'turn-1', status: 'mystery', started_at: 'x'})),
      [],
      origin,
    );

    // Post-terminal full snapshots: empty (before the append), then with the late append. Nothing vanishes.
    assert.equal((await applySnapshot(app, [])).applied, true, origin);
    assert.deepEqual(app.rendered(VIEW), BOTH_PENDING, origin);
    assert.equal((await applySnapshot(app, oldServerRows(undefined))).applied, true, origin);
    assert.deepEqual(app.rendered(VIEW), APPENDED_AND_PENDING, origin);
    assert.equal(pendingCount(app), 2, origin);

    // A later poll reports the same turn terminal: one upgrade, then the post-confirmation snapshot hands off.
    const confirmations = planServerEndConfirmations(app.lifecycle.unconfirmedServerEndTurns(), () => ({turn_id: 'turn-1', status: 'completed', started_at: 'x'}));
    assert.deepEqual(confirmations, [[VIEW, 'turn-1']], origin);
    app.refreshes.length = 0;
    assert.equal(app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1').applied, true, origin);
    assert.deepEqual(app.refreshes, [VIEW], origin);
    assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, terminal.outcome, `${origin}: outcome kept`);
    assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.retainPartialContent, terminal.retainPartialContent, origin);
    assert.equal((await applySnapshot(app, oldServerRows(undefined))).applied, true, origin);
    assert.deepEqual(app.rendered(VIEW), CONVERGED, origin);
    assert.equal(pendingCount(app), 0, origin);
  }
});

test('S16-R1: actual server-end producers (completed stream, terminal SSE error, attach idle, no-active-run stop, recognized poll status) hand off exactly once on the post-confirmation snapshot, metadata on/off/corrupt', async () => {
  const producers = {
    'completed stream': async ({app, run}) => {
      responses.push(
        streamResponse([
          {event: 'run', data: {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00.000Z', status: 'running'}},
          {event: 'completed', data: {message: {...replyRow('turn-1', 'answer'), parts: []}, committed: true}},
          {event: 'done', data: {}},
        ]),
      );
      await settleAppRunStream(app, run.attemptId, streamSessionRun('root', 'question', {clientMessageId: run.action.clientMessageId}), 'submit');
      assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'completed');
    },
    'terminal SSE error': async ({app, run}) => {
      responses.push(
        streamResponse([
          {event: 'run', data: {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00.000Z', status: 'running'}},
          {event: 'error', data: {message: 'provider failed'}},
          {event: 'done', data: {}},
        ]),
      );
      const failure = await settleAppRunStream(app, run.attemptId, streamSessionRun('root', 'question'), 'submit');
      assert.ok(failure instanceof RunTerminalError);
      assert.equal(failure.message, 'provider failed', 'the exact error text is preserved');
      assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'failed');
    },
    'attach answered idle': async ({app, run}) => {
      responses.push(streamResponse([{event: 'idle', data: {}}]));
      await settleAppRunStream(app, run.attemptId, attachSessionRun('root'));
      assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'unknown');
    },
    'no active run on stop (run bound before issue)': async ({app, turns}) => {
      const {stopped, establishedRun} = await appStop(app, turns, {stopped: false});
      assert.equal(stopped, false);
      assert.deepEqual(establishedRun, {attemptId: app.lifecycle.getViewState(VIEW).activeAttempt.attemptId, turnId: 'turn-1'});
    },
    'recognized poll status': ({app, turns}) => {
      const [ended] = planQuietStreamTerminals(turns.entries(), () => ({turn_id: 'turn-1', status: 'aborted', started_at: 'x'}));
      assert.equal(ended.serverEnded, true);
      assert.equal(noteDetachedRunTerminal(app.lifecycle, turns, VIEW, ended), true);
    },
  };
  for (const [producer, end] of Object.entries(producers)) {
    for (const ui of UI_VARIANTS) {
      const label = `${producer} / ${JSON.stringify(ui)}`;
      const context = await startOldServerRun();
      const {app} = context;
      // Begun before the server end: stale once the end is recorded, so it can never hand off.
      const early = deferred();
      const earlyRun = app.snapshot(VIEW, early);
      await end(context);
      assert.notEqual(app.lifecycle.getViewState(VIEW).lastTerminal.serverEndFrontier, undefined, label);
      assert.deepEqual(app.lifecycle.unconfirmedServerEndTurns(), [], label);
      early.resolve(ok(oldServerRows(ui)));
      assert.deepEqual(await earlyRun, {applied: false}, label);
      app.flushReact();
      assert.deepEqual(app.rendered(VIEW), BOTH_PENDING, label);

      assert.equal((await applySnapshot(app, oldServerRows(ui))).applied, true, label);
      assert.deepEqual(app.rendered(VIEW), CONVERGED, label);
      assert.equal(pendingCount(app), 0, label);
      // Further refreshes and repeated evidence change nothing.
      const generation = app.lifecycle.getViewState(VIEW).snapshotGeneration;
      app.lifecycle.noteRunTerminal(VIEW, context.run.attemptId, {outcome: 'unknown', serverEnded: true});
      assert.equal(app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1').applied, false, label);
      assert.equal(app.lifecycle.getViewState(VIEW).snapshotGeneration, generation, label);
      await applySnapshot(app, oldServerRows(ui));
      assert.deepEqual(app.rendered(VIEW), CONVERGED, label);
    }
  }
});

test('S16-R1: a later confirmation upgrades once; requests begun before it never hand off; the confirming snapshot is not its own barrier; wrong turn, replaced attempt and disposed/reopened views are ignored', async () => {
  // Local unknown end first; a snapshot started before the poll confirmation resolves after it.
  const {app, turns} = await startOldServerRun();
  noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {outcome: 'unknown', retainPartialContent: true});
  const before = deferred();
  const beforeRun = app.snapshot(VIEW, before);
  assert.equal(app.lifecycle.confirmRunServerEnd(VIEW, 'turn-other').applied, false, 'wrong turn');
  app.etags.set(VIEW, '"before"');
  app.refreshes.length = 0;
  const generation = app.lifecycle.getViewState(VIEW).snapshotGeneration;
  assert.equal(app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1').applied, true);
  assert.equal(app.lifecycle.getViewState(VIEW).snapshotGeneration, generation + 1);
  assert.equal(app.etags.has(VIEW), false, 'the confirmation clears the ETag');
  assert.deepEqual(app.refreshes, [VIEW]);
  // Duplicate confirmations (poll repeats, a late terminal note) neither advance nor re-request.
  assert.equal(app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1').applied, false);
  assert.equal(noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {turnId: 'turn-1', outcome: 'completed', serverEnded: true}), true);
  assert.equal(app.lifecycle.getViewState(VIEW).snapshotGeneration, generation + 1);
  assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'unknown', 'first terminal outcome is not overwritten');
  assert.deepEqual(app.refreshes, [VIEW]);
  before.resolve(ok(oldServerRows(undefined)));
  assert.deepEqual(await beforeRun, {applied: false});
  app.flushReact();
  assert.deepEqual(app.rendered(VIEW), BOTH_PENDING);
  assert.equal((await applySnapshot(app, oldServerRows(undefined))).applied, true);
  assert.deepEqual(app.rendered(VIEW), CONVERGED);

  // The snapshot that first shows the terminal status applies under its pre-confirmation ticket: it keeps
  // the actions; only the snapshot after the resulting confirmation hands them off.
  const second = await startOldServerRun();
  settleRunCleanup(second.app.lifecycle, {viewKey: VIEW, attemptId: second.run.attemptId, controllerOwned: true, aborted: false});
  assert.equal((await applySnapshot(second.app, oldServerRows(undefined))).applied, true);
  assert.deepEqual(second.app.rendered(VIEW), APPENDED_AND_PENDING);
  for (const [viewKey, turnId] of planServerEndConfirmations(second.app.lifecycle.unconfirmedServerEndTurns(), () => ({turn_id: 'turn-1', status: 'failed', started_at: 'x'}))) {
    second.app.lifecycle.confirmRunServerEnd(viewKey, turnId);
  }
  assert.equal(pendingCount(second.app), 2);
  await applySnapshot(second.app, oldServerRows(undefined));
  assert.deepEqual(second.app.rendered(VIEW), CONVERGED);

  // A replaced attempt: the old turn's confirmation cannot touch the new attempt's action.
  const replaced = await startOldServerRun();
  settleRunCleanup(replaced.app.lifecycle, {viewKey: VIEW, attemptId: replaced.run.attemptId, controllerOwned: true, aborted: false});
  const next = replaced.app.submit(VIEW, 'next');
  assert.deepEqual(replaced.app.lifecycle.unconfirmedServerEndTurns(), []);
  const replacedGeneration = replaced.app.lifecycle.getViewState(VIEW).snapshotGeneration;
  assert.equal(replaced.app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1').applied, false);
  assert.equal(replaced.app.lifecycle.getViewState(VIEW).snapshotGeneration, replacedGeneration);
  await applySnapshot(replaced.app, oldServerRows(undefined));
  assert.equal(replaced.app.lifecycle.getPendingInputs(VIEW).attemptId, next.attemptId);
  assert.deepEqual(replaced.app.lifecycle.getPendingInputs(VIEW).entries.map(entry => entry.message.text), ['next']);

  // Disposed, then reopened: a confirmation for the old turn finds nothing to confirm.
  const disposed = await startOldServerRun();
  settleRunCleanup(disposed.app.lifecycle, {viewKey: VIEW, attemptId: disposed.run.attemptId, controllerOwned: true, aborted: false});
  disposed.app.retained.delete(VIEW);
  assert.deepEqual(disposed.app.lifecycle.unconfirmedServerEndTurns(), []);
  assert.equal(disposed.app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1').applied, false);
  disposed.app.lifecycle.disposeViews([VIEW]);
  disposed.app.retained.add(VIEW);
  disposed.app.refreshes.length = 0;
  assert.equal(disposed.app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1').applied, false);
  assert.deepEqual(disposed.app.refreshes, []);
  disposed.app.flushReact();
  assert.deepEqual(disposed.app.rendered(VIEW), []);
});

test('S16-R1: after confirmation, 304/error/abort/history failure and a rejected delayed publication keep the actions; exact persisted ids still reconcile without any server-end evidence, even after a disconnect', async () => {
  const {app, run} = await startOldServerRun();
  await settleAppRunStream(app, run.attemptId, Promise.reject(new RunTerminalError('provider failed')));
  const notModified = deferred();
  const notModifiedRun = app.snapshot(VIEW, notModified);
  notModified.resolve({kind: 'not_modified'});
  await notModifiedRun;
  const failing = deferred();
  const failingRun = app.snapshot(VIEW, failing);
  failing.reject(new Error('offline'));
  await assert.rejects(failingRun);
  let cancelled = false;
  const aborted = deferred();
  const abortedRun = app.snapshot(VIEW, aborted, {isCancelled: () => cancelled});
  cancelled = true;
  aborted.resolve(ok(oldServerRows(undefined)));
  await abortedRun;
  const history = deferred();
  const historyRun = app.snapshot(VIEW, history, {prepareHistory: async () => ({ok: false})});
  history.resolve(ok(oldServerRows(undefined)));
  await historyRun;
  app.flushReact();
  assert.deepEqual(app.rendered(VIEW), BOTH_PENDING);
  assert.equal(pendingCount(app), 2);

  // The handing-off snapshot is computed, but a new attempt begins before React publishes it: the canonical
  // write is rejected, so the retired overlays stay visible; the new attempt's action is kept.
  const handoff = deferred();
  const handoffRun = app.snapshot(VIEW, handoff);
  handoff.resolve(ok(oldServerRows(undefined)));
  assert.equal((await handoffRun).applied, true);
  assert.equal(pendingCount(app), 0);
  app.submit(VIEW, 'newer');
  app.flushReact();
  assert.equal(app.react.threads[VIEW], undefined, 'the canonical write was rejected');
  assert.deepEqual(app.rendered(VIEW), [...BOTH_PENDING, 'user:newer']);
  await applySnapshot(app, oldServerRows(undefined));
  assert.deepEqual(app.rendered(VIEW), [...CONVERGED, 'user:newer']);

  // Positive evidence needs no server end: accepted id, then a disconnect, then the snapshot with that id.
  const exact = createAppHarness([VIEW]);
  const exactRun = exact.submit(VIEW, 'question');
  exact.lifecycle.bindRunTurnId(VIEW, exactRun.attemptId, 'turn-1');
  exact.lifecycle.noteInputAccepted(VIEW, exactRun.attemptId, {turn_id: 'turn-1', has_message: true, message_id: 'session-user-o2'});
  await settleAppRunStream(exact, exactRun.attemptId, Promise.reject(new Error('the run stream ended before completion and could not be restored')));
  assert.equal(exact.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'disconnected');
  assert.equal(exact.lifecycle.getViewState(VIEW).lastTerminal.serverEndFrontier, undefined);
  await applySnapshot(exact, [userRow('session-user-o2', 'question')]);
  assert.deepEqual(exact.rendered(VIEW), ['user:question']);
  assert.equal(pendingCount(exact), 0);
});

// S16-R2: an absence observation (Stop's "no active run", a reconnect's idle) made before the start is
// known to have registered proves nothing about that start; only a run established beforehand can end by it.
const QUESTION_PENDING = ['user:question'];
const startRows = ui => [userRow('session-user-o2', 'question', ui), replyRow('r2', 'answer')];
const START_APPENDED_AND_PENDING = ['user:question', 'assistant:answer', 'user:question'];
const START_CONVERGED = ['user:question', 'assistant:answer'];

/** After a negative observation left the view unconfirmed: 304, error, empty and late-append snapshots keep the overlay. */
async function assertUnconfirmedStartKept(app, ui, label) {
  assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.serverEndFrontier, undefined, label);
  const notModified = deferred();
  const notModifiedRun = app.snapshot(VIEW, notModified);
  notModified.resolve({kind: 'not_modified'});
  await notModifiedRun;
  const failing = deferred();
  const failingRun = app.snapshot(VIEW, failing);
  failing.reject(new Error('offline'));
  await assert.rejects(failingRun);
  app.flushReact();
  assert.deepEqual(app.rendered(VIEW), QUESTION_PENDING, label);
  assert.equal((await applySnapshot(app, [])).applied, true, label);
  assert.deepEqual(app.rendered(VIEW), QUESTION_PENDING, `${label}: empty snapshot before the late append`);
  assert.equal((await applySnapshot(app, startRows(ui))).applied, true, label);
  assert.deepEqual(app.rendered(VIEW), START_APPENDED_AND_PENDING, `${label}: the late append never erases it`);
  assert.equal(pendingCount(app), 1, label);
}

/** Starts a real `streamSessionRun` whose POST is still in flight; App's onRun binds the attempt. */
async function startInFlightSubmit(app) {
  const run = app.submit(VIEW, 'question');
  const post = deferred();
  responses.push(() => post.promise);
  const controller = new AbortController();
  const stream = streamSessionRun('root', 'question', {
    signal: controller.signal,
    clientMessageId: run.action.clientMessageId,
    onRun: state => app.lifecycle.bindRunTurnId(VIEW, run.attemptId, state.turn_id),
  });
  stream.catch(() => {});
  await settle();
  app.flushReact();
  return {run, post, controller, stream};
}

test('S16-R2: Stop before the start is bound — absence and a binding that arrives before the reply never confirm; replaced/disposed owners ignore old evidence; accepted stop stays cancellation-only', async () => {
  for (const ui of UI_VARIANTS) {
    const label = JSON.stringify(ui);

    // 1. Unbound start + Stop answered "no active run": local unknown end, no server-end frontier.
    {
      const app = createAppHarness([VIEW]);
      const turns = new Map();
      const inFlight = await startInFlightSubmit(app);
      assert.deepEqual(app.rendered(VIEW), QUESTION_PENDING, label);
      const {stopped, establishedRun} = await appStop(app, turns, {stopped: false});
      assert.equal(stopped, false, label);
      assert.equal(establishedRun, undefined, label);
      assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'unknown', label);
      // App aborts the owned controller; the late POST outcome is no longer owned.
      inFlight.controller.abort();
      inFlight.post.reject(new DOMException('aborted', 'AbortError'));
      await assert.rejects(inFlight.stream);
      await assertUnconfirmedStartKept(app, ui, `${label} unbound stop`);
      // Never bound: no turn to confirm later, so it stays until a new attempt/reattach/reset.
      assert.deepEqual(app.lifecycle.unconfirmedServerEndTurns(), [], label);
    }

    // 2. Stop issued unbound; the server looked (absence), then a valid run frame binds before the reply is consumed.
    {
      const app = createAppHarness([VIEW]);
      const turns = new Map();
      const inFlight = await startInFlightSubmit(app);
      let body;
      const {stopped} = await appStop(app, turns, {stopped: false}, async () => {
        // The start registers and its run frame arrives; the stream stays open.
        const encoded = new TextEncoder().encode(sse('run', {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00.000Z', status: 'running'}));
        inFlight.post.resolve(
          new Response(new ReadableStream({start: streamController => {
            body = streamController;
            streamController.enqueue(encoded);
          }}), {headers: {'Content-Type': 'text/event-stream'}}),
        );
        for (let i = 0; i < 20 && app.lifecycle.getViewState(VIEW).activeAttempt.turnId === undefined; i += 1) {
          await settle();
        }
        assert.equal(app.lifecycle.getViewState(VIEW).activeAttempt.turnId, 'turn-1', `${label}: bound before the reply`);
      });
      assert.equal(stopped, false, label);
      turns.set(VIEW, 'turn-1');
      inFlight.controller.abort();
      body.error(new DOMException('aborted', 'AbortError'));
      await assert.rejects(inFlight.stream);
      await assertUnconfirmedStartKept(app, ui, `${label} bound after issue`);
      // The run is now known: a later recognized poll status confirms it once and the next snapshot converges.
      const confirmations = planServerEndConfirmations(app.lifecycle.unconfirmedServerEndTurns(), () => ({turn_id: 'turn-1', status: 'completed', started_at: 'x'}));
      assert.deepEqual(confirmations, [[VIEW, 'turn-1']], label);
      assert.equal(app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1').applied, true, label);
      assert.equal((await applySnapshot(app, startRows(ui))).applied, true, label);
      assert.deepEqual(app.rendered(VIEW), START_CONVERGED, label);
      assert.equal(pendingCount(app), 0, label);
    }

    // 3. Captured for a bound run, but the owner is replaced (new attempt) or disposed before the reply.
    for (const change of ['new attempt', 'disposed', 'disposed and reopened']) {
      const app = createAppHarness([VIEW]);
      const first = app.submit(VIEW, 'question');
      app.lifecycle.bindRunTurnId(VIEW, first.attemptId, 'turn-1');
      const turns = new Map([[VIEW, 'turn-1']]);
      let second;
      const {establishedRun} = await appStop(app, turns, {stopped: false}, () => {
        if (change === 'new attempt') {
          second = app.submit(VIEW, 'follow-up');
        } else {
          app.lifecycle.disposeViews([VIEW]);
          app.retained.delete(VIEW);
          if (change === 'disposed and reopened') {
            app.retained.add(VIEW);
            second = app.submit(VIEW, 'follow-up');
          }
        }
      });
      const tag = `${label} ${change}`;
      assert.deepEqual(establishedRun, {attemptId: first.attemptId, turnId: 'turn-1'}, tag);
      assert.equal(absenceConfirmsEstablishedRun(app.lifecycle, VIEW, establishedRun), false, tag);
      const terminal = app.lifecycle.getViewState(VIEW)?.lastTerminal;
      assert.equal(terminal?.serverEndFrontier, undefined, tag);
      if (second !== undefined) {
        app.flushReact();
        assert.ok(app.rendered(VIEW).includes('user:follow-up'), `${tag}: the newer action is kept`);
        await applySnapshot(app, startRows(ui));
        assert.ok(app.rendered(VIEW).includes('user:follow-up'), `${tag}: the newer action survives a snapshot`);
        assert.equal(app.lifecycle.isAttemptCurrent(VIEW, second.attemptId), true, tag);
      }
    }

    // 4. Accepted stop of an unbound start: cancellation only, never server end.
    {
      const app = createAppHarness([VIEW]);
      app.submit(VIEW, 'question');
      app.flushReact();
      const {stopped} = await appStop(app, new Map(), {stopped: true, turn_id: 'turn-1'});
      assert.equal(stopped, true, label);
      assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'aborted', label);
      await assertUnconfirmedStartKept(app, ui, `${label} accepted stop`);
    }
  }
});

async function withImmediateReconnect(run) {
  const original = {
    attempts: appConfig.run_stream_reconnect_max_attempts,
    baseDelay: appConfig.run_stream_reconnect_base_delay_ms,
    maxDelay: appConfig.run_stream_reconnect_max_delay_ms,
  };
  appConfig.run_stream_reconnect_max_attempts = 1;
  appConfig.run_stream_reconnect_base_delay_ms = 0;
  appConfig.run_stream_reconnect_max_delay_ms = 0;
  try {
    return await run();
  } finally {
    appConfig.run_stream_reconnect_max_attempts = original.attempts;
    appConfig.run_stream_reconnect_base_delay_ms = original.baseDelay;
    appConfig.run_stream_reconnect_max_delay_ms = original.maxDelay;
  }
}

test('S16-R2: submit reconnect idle — after an ambiguous start failure with no run frame it stays unconfirmed (unknown notice unchanged); after an observed run frame it converges once, metadata on/off/corrupt', async () => {
  const runFrame = {event: 'run', data: {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00.000Z', status: 'running'}};
  const unboundOrigins = {
    'POST transport failure': () => {
      throw new TypeError('fetch failed');
    },
    'POST retryable 503': () => Response.json({error: 'unavailable'}, {status: 503}),
  };
  await withImmediateReconnect(async () => {
    for (const ui of UI_VARIANTS) {
      for (const [origin, firstResponse] of Object.entries(unboundOrigins)) {
        const label = `${origin} / ${JSON.stringify(ui)}`;
        const app = createAppHarness([VIEW]);
        const run = app.submit(VIEW, 'question');
        app.flushReact();
        requests.length = 0;
        responses.push(firstResponse, streamResponse([{event: 'idle', data: {}}]));
        let result;
        await settleAppRunStream(
          app,
          run.attemptId,
          streamSessionRun('root', 'question', {
            clientMessageId: run.action.clientMessageId,
            onRun: state => app.lifecycle.bindRunTurnId(VIEW, run.attemptId, state.turn_id),
          }).then(value => (result = value)),
          'submit',
        );
        assert.deepEqual(requests.map(request => request.method), ['POST', 'GET'], label);
        assert.equal(result.idle, true, label);
        assert.equal(result.attached, undefined, `${label}: no run frame was observed`);
        // The presentation is unchanged: the unknown-outcome branch and its notice.
        assert.equal(isRunOutcomeUnknown(result), true, label);
        assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'unknown', label);
        await assertUnconfirmedStartKept(app, ui, label);
        assert.deepEqual(app.lifecycle.unconfirmedServerEndTurns(), [], label);
      }

      // Control: the POST stream observed a valid run frame, then the connection dropped and the reconnect found it gone.
      const label = `observed run / ${JSON.stringify(ui)}`;
      const app = createAppHarness([VIEW]);
      const run = app.submit(VIEW, 'question');
      app.flushReact();
      responses.push(streamResponse([runFrame]), streamResponse([{event: 'idle', data: {}}]));
      const early = deferred();
      const earlyRun = app.snapshot(VIEW, early);
      let result;
      await settleAppRunStream(
        app,
        run.attemptId,
        streamSessionRun('root', 'question', {
          clientMessageId: run.action.clientMessageId,
          onRun: state => app.lifecycle.bindRunTurnId(VIEW, run.attemptId, state.turn_id),
        }).then(value => (result = value)),
        'submit',
      );
      assert.deepEqual({idle: result.idle, attached: result.attached}, {idle: true, attached: true}, label);
      assert.notEqual(app.lifecycle.getViewState(VIEW).lastTerminal.serverEndFrontier, undefined, label);
      early.resolve(ok(startRows(ui)));
      assert.deepEqual(await earlyRun, {applied: false}, `${label}: begun before the end`);
      app.flushReact();
      assert.deepEqual(app.rendered(VIEW), QUESTION_PENDING, label);
      assert.equal((await applySnapshot(app, startRows(ui))).applied, true, label);
      assert.deepEqual(app.rendered(VIEW), START_CONVERGED, label);
      assert.equal(pendingCount(app), 0, label);
      const generation = app.lifecycle.getViewState(VIEW).snapshotGeneration;
      app.lifecycle.noteRunTerminal(VIEW, run.attemptId, {outcome: 'unknown', serverEnded: true});
      assert.equal(app.lifecycle.getViewState(VIEW).snapshotGeneration, generation, `${label}: exactly once`);
    }
  });
  // The pure classification App consumes, including a frame observed on an attempt that never bound.
  assert.equal(settledSubmitServerEnded({}, undefined), true);
  assert.equal(settledSubmitServerEnded({idle: true}, 'turn-1'), false);
  assert.equal(settledSubmitServerEnded({idle: true, attached: true}, undefined), false);
  assert.equal(settledSubmitServerEnded({idle: true, attached: true}, 'turn-1'), true);
});

test('snapshot pipeline: 304, error, abort, dependent-history failure and stale tickets never retire; exact id without UI does; text never matches', async () => {
  const app = createAppHarness(['root:s1']);
  const view = 'root:s1';
  const attemptId = app.lifecycle.beginRunAttempt(view, {kind: 'attach', turnId: 'turn-1'}).attemptId;
  const pending = deferred();
  const steering = app.steer(view, 'steer', () => pending.promise);
  pending.resolve({turn_id: 'turn-1', pending: 1, sequence: 1});
  await steering;
  app.lifecycle.noteSteer(view, attemptId, {turn_id: 'turn-1', sequence: 1, has_message: true, message_id: 'session-user-o5', persisted_through: 1});
  const persisted = [userRow('session-user-o5', 'steer')];

  const notModified = deferred();
  const notModifiedRun = app.snapshot(view, notModified);
  notModified.resolve({kind: 'not_modified'});
  await notModifiedRun;
  const failing = deferred();
  const failingRun = app.snapshot(view, failing);
  failing.reject(new Error('offline'));
  await assert.rejects(failingRun);
  let cancelled = false;
  const aborted = deferred();
  const abortedRun = app.snapshot(view, aborted, {isCancelled: () => cancelled});
  cancelled = true;
  aborted.resolve(ok(persisted));
  await abortedRun;
  const history = deferred();
  const historyRun = app.snapshot(view, history, {prepareHistory: async () => ({ok: false})});
  history.resolve(ok(persisted));
  await historyRun;
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:steer']);
  assert.equal(app.lifecycle.getPendingInputs(view).entries.length, 1);

  // Same text under another id is never the action's row: only the exact persisted id reconciles it.
  const textOnly = deferred();
  const textOnlyRun = app.snapshot(view, textOnly);
  textOnly.resolve(ok([userRow('session-user-o1', 'steer'), userRow('session-user-o5', 'steer')]));
  await textOnlyRun;
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:steer', 'user:steer']);
  assert.equal(app.lifecycle.getPendingInputs(view).entries.length, 0);
});

test('delayed React publication: a rejected canonical write keeps the retired bubble; a later steer survives; the two updaters always agree', async () => {
  const app = createAppHarness(['root:s1']);
  const view = 'root:s1';
  const attemptId = app.lifecycle.beginRunAttempt(view, {kind: 'attach', turnId: 'turn-1'}).attemptId;
  const first = deferred();
  const firstSteer = app.steer(view, 'one', () => first.promise);
  first.resolve({turn_id: 'turn-1', pending: 1, sequence: 1});
  await firstSteer;
  app.lifecycle.noteSteer(view, attemptId, {turn_id: 'turn-1', sequence: 1, has_message: true, message_id: 'session-user-o1', persisted_through: 1});
  app.flushReact();

  // The snapshot is computed (and the action retired in the lifecycle), but React runs the updaters
  // only after a newer marker and a newer steer: the canonical write is rejected by its ticket check.
  const fetched = deferred();
  const run = app.snapshot(view, fetched);
  fetched.resolve(ok([userRow('session-user-o1', 'one')]));
  assert.equal((await run).applied, true);
  assert.equal(app.lifecycle.getPendingInputs(view).entries.length, 0);
  const second = deferred();
  const secondSteer = app.steer(view, 'two', () => second.promise);
  app.lifecycle.noteSteerState(view, attemptId, {turn_id: 'turn-1', persisted_through: 1, last: {sequence: 1, has_message: true, message_id: 'session-user-o1'}, closed: false});
  app.lifecycle.noteSteer(view, attemptId, {turn_id: 'turn-1', sequence: 9, has_message: false, persisted_through: 1});
  app.flushReact();
  assert.equal(app.react.threads[view], undefined, 'the stale canonical write was rejected');
  assert.deepEqual(app.rendered(view), ['user:one', 'user:two'], 'neither bubble is lost');

  // The next published snapshot prunes the retired bubble exactly once; the newer one stays.
  const next = deferred();
  const nextRun = app.snapshot(view, next);
  next.resolve(ok([userRow('session-user-o1', 'one')]));
  await nextRun;
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:one', 'user:two']);
  assert.deepEqual(app.react.presentation[view].items.map(item => item.message.text), ['two']);
  assert.deepEqual(app.react.threads[view].map(row => row.id), ['session-user-o1']);
  second.resolve({turn_id: 'turn-1', pending: 1, sequence: 2});
  await secondSteer;

  // Eager threads updater at enqueue, overlay updater after a newer marker: still one decision.
  const eager = createAppHarness(['root:s1']);
  const eagerAttempt = eager.lifecycle.beginRunAttempt(view, {kind: 'attach', turnId: 'turn-1'}).attemptId;
  const eagerPost = deferred();
  const eagerSteer = eager.steer(view, 'eager', () => eagerPost.promise);
  eagerPost.resolve({turn_id: 'turn-1', pending: 1, sequence: 1});
  await eagerSteer;
  eager.lifecycle.noteSteer(view, eagerAttempt, {turn_id: 'turn-1', sequence: 1, has_message: true, message_id: 'session-user-o1', persisted_through: 1});
  eager.flushReact();
  const eagerFetch = deferred();
  const eagerRun = eager.snapshot(view, eagerFetch);
  eagerFetch.resolve(ok([userRow('session-user-o1', 'eager')]));
  await eagerRun;
  // React computes the first (threads) updater eagerly, before the newer marker.
  eager.queue.shift()();
  eager.lifecycle.noteSteer(view, eagerAttempt, {turn_id: 'turn-1', sequence: 2, has_message: false, persisted_through: 2});
  eager.flushReact();
  assert.deepEqual(eager.rendered(view), ['user:eager']);

  // A new attempt queued behind a delayed commit: the old attempt's retired bubble waits for canonical
  // rows; nothing of the old attempt is recreated, and the new attempt's bubble is kept.
  const handoff = createAppHarness(['root:s1']);
  const old = handoff.submit(view, 'old');
  handoff.lifecycle.bindRunTurnId(view, old.attemptId, 'turn-1');
  handoff.lifecycle.noteInputAccepted(view, old.attemptId, {turn_id: 'turn-1', has_message: true, message_id: 'session-user-o1'});
  const oldFetch = deferred();
  const oldRun = handoff.snapshot(view, oldFetch);
  oldFetch.resolve(ok([userRow('session-user-o1', 'old')]));
  await oldRun;
  handoff.submit(view, 'new');
  handoff.flushReact();
  assert.deepEqual(handoff.rendered(view), ['user:old', 'user:new']);
  assert.equal(handoff.lifecycle.getPendingInputs(view).entries.length, 1);
});

test('attached views keep merging steers after hydration; client-owned runs snapshot while active and keep the bubble until it is persisted; page/hydration/list writes acknowledge nothing', async () => {
  const app = createAppHarness(['root:s1']);
  const view = 'root:s1';
  const attemptId = app.lifecycle.beginRunAttempt(view, {kind: 'attach', turnId: 'turn-1'}).attemptId;
  const hydrate = deferred();
  const hydrateRun = app.snapshot(view, hydrate);
  hydrate.resolve(ok([userRow('session-user-o0', 'start'), replyRow('r0', 'partial reply')]));
  await hydrateRun;
  app.flushReact();
  const post = deferred();
  const steering = app.steer(view, 'adjust', () => post.promise);
  post.resolve({turn_id: 'turn-1', pending: 1, sequence: 1});
  await steering;
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:start', 'assistant:partial reply', 'user:adjust']);

  // Older-page prepend, full-message hydration and a list write are not full snapshots.
  app.setThreads(current => ({...current, [view]: [userRow('session-user-o-old', 'older'), ...current[view]]}));
  app.setThreads(current => ({...current, [view]: current[view].map(row => (row.id === 'r0' ? {...row, text: 'partial reply (full)'} : row))}));
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:older', 'user:start', 'assistant:partial reply (full)', 'user:adjust']);
  app.setThreads(current => ({...current, [view]: [...current[view], replyRow('r1', 'more'), userRow('session-user-o9', 'adjust')]}));
  app.flushReact();
  assert.equal(app.lifecycle.getPendingInputs(view).entries.length, 1, 'a list write does not acknowledge');

  // The continued configured snapshot after the steer's append evidence reconciles it.
  app.lifecycle.noteSteer(view, attemptId, {turn_id: 'turn-1', sequence: 1, has_message: true, message_id: 'session-user-o9', persisted_through: 1});
  const continued = deferred();
  const continuedRun = app.snapshot(view, continued);
  continued.resolve(ok([userRow('session-user-o0', 'start'), replyRow('r0', 'partial reply'), replyRow('r1', 'more'), userRow('session-user-o9', 'adjust')]));
  await continuedRun;
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:start', 'assistant:partial reply', 'assistant:more', 'user:adjust']);

  // Client-owned run: its configured snapshots continue while active (Step 17). A snapshot applied before
  // the input's acceptance keeps the bubble; the terminal barrier's refresh consumes the merge.
  const owned = createAppHarness(['root:s2']);
  owned.setThreads(() => ({'root:s2': [userRow('session-user-o0', 'before'), replyRow('r0', 'before reply')]}));
  owned.flushReact();
  const submitted = owned.submit('root:s2', 'question');
  owned.lifecycle.bindRunTurnId('root:s2', submitted.attemptId, 'turn-5');
  const active = deferred();
  const activeRun = owned.snapshot('root:s2', active);
  active.resolve(ok([userRow('session-user-o0', 'before'), replyRow('r0', 'before reply')]));
  assert.equal((await activeRun).applied, true);
  owned.flushReact();
  assert.deepEqual(owned.rendered('root:s2'), ['user:before', 'assistant:before reply', 'user:question']);
  owned.lifecycle.noteInputAccepted('root:s2', submitted.attemptId, {turn_id: 'turn-5', has_message: true, message_id: 'session-user-o7', client_message_id: submitted.action.clientMessageId});
  owned.refreshes.length = 0;
  owned.lifecycle.noteRunTerminal('root:s2', submitted.attemptId, {outcome: 'completed', retainPartialContent: false});
  assert.deepEqual(owned.refreshes, ['root:s2']);
  const terminal = deferred();
  const terminalRun = owned.snapshot('root:s2', terminal);
  terminal.resolve(ok([userRow('session-user-o0', 'before'), replyRow('r0', 'before reply'), userRow('session-user-o7', 'question'), replyRow('resp-1', 'answer')]));
  await terminalRun;
  owned.flushReact();
  assert.deepEqual(owned.rendered('root:s2'), ['user:before', 'assistant:before reply', 'user:question', 'assistant:answer']);
  assert.equal(owned.react.presentation['root:s2'], undefined);
});

test('reset, compaction, disposal/reopen clear only their view; late callbacks never recreate; long replay keeps state bounded', async () => {
  const app = createAppHarness(['root:s1', 'root:s2']);
  const other = app.submit('root:s2', 'other view');
  app.flushReact();

  // Reset.
  let run = app.submit('root:s1', 'reset me');
  app.flushReact();
  app.lifecycle.resetView('root:s1');
  app.lifecycle.noteInputAccepted('root:s1', run.attemptId, {turn_id: 'turn-1', has_message: true, message_id: 'x'});
  assert.equal(app.lifecycle.recordSteerEnqueued('root:s1', run.attemptId, run.action.localId, 1).length, 0);
  assert.equal(app.lifecycle.failPendingInputRequest('root:s1', run.attemptId, run.action.localId), undefined);
  assert.equal(app.lifecycle.enqueuePendingInput('root:s1', run.attemptId, {origin: 'steer', localId: 'late', message: userRow('late', 'late'), anchor: {kind: 'end'}}), false);
  app.flushReact();
  assert.deepEqual(app.rendered('root:s1'), []);
  assert.deepEqual(app.rendered('root:s2'), ['user:other view']);

  // Successful compaction invalidation.
  run = app.submit('root:s1', 'compact me');
  app.flushReact();
  const compaction = await runOwnedViewOperation({
    lifecycle: app.lifecycle,
    viewKey: 'root:s1',
    invalidateOnEntry: false,
    perform: async () => 'done',
    invalidateOn: outcome => outcome.ok,
  });
  assert.equal(compaction.owned, true);
  app.flushReact();
  assert.deepEqual(app.rendered('root:s1'), []);
  assert.equal(app.lifecycle.getPendingInputs('root:s1'), undefined);

  // Disposal and reopen.
  run = app.submit('root:s1', 'close me');
  app.flushReact();
  app.retained.delete('root:s1');
  app.lifecycle.disposeViews(['root:s1']);
  app.retained.add('root:s1');
  app.lifecycle.noteSteer('root:s1', run.attemptId, {turn_id: 'turn-1', sequence: 1, has_message: true, message_id: 'y', persisted_through: 1});
  app.flushReact();
  assert.deepEqual(app.rendered('root:s1'), []);
  assert.deepEqual(app.rendered('root:s2'), ['user:other view']);
  assert.equal(app.lifecycle.getPendingInputs('root:s2').attemptId, other.attemptId);

  // A long run with many markers and replays keeps only compact progress.
  const attemptId = app.lifecycle.beginRunAttempt('root:s1', {kind: 'attach', turnId: 'turn-long'}).attemptId;
  for (let sequence = 1; sequence <= 300; sequence += 1) {
    app.lifecycle.noteSteer('root:s1', attemptId, {turn_id: 'turn-long', sequence, has_message: true, message_id: `m${sequence}`, persisted_through: sequence});
    app.lifecycle.noteSteerState('root:s1', attemptId, {turn_id: 'turn-long', persisted_through: sequence - 1});
    app.lifecycle.noteSteerDropped('root:s1', attemptId, {turn_id: 'turn-long', messages: [{sequence: sequence + 1000, client_message_id: `t${sequence}`}]});
  }
  const state = app.lifecycle.getPendingInputs('root:s1');
  assert.equal(state.entries.length, 0);
  assert.equal(Object.keys(state.bufferedMarkersBySequence).length, 0);
  assert.equal(Object.keys(state.droppedBySequence).length, 0);
  assert.equal(state.persistedThrough, 300);
  const generation = app.lifecycle.getViewState('root:s1').snapshotGeneration;
  app.lifecycle.noteSteerState('root:s1', attemptId, {turn_id: 'turn-long', persisted_through: 300});
  assert.equal(app.lifecycle.getViewState('root:s1').snapshotGeneration, generation);
  app.flushReact();
  assert.equal(Object.keys(app.react.presentation).sort().join(','), 'root:s2');
});

test('presentation merge: anchors keep the bubble next to the row it followed, prepends do not move it, and a vanished anchor goes last', () => {
  const rows = [userRow('a', 'a'), replyRow('b', 'b')];
  let state = EMPTY_PENDING_PRESENTATION;
  state = applyPendingPresentationOp(state, {kind: 'add', viewKey: 'v', localId: 'l1', message: userRow('l1', 'one'), anchor: pendingAnchorFor(rows)});
  state = applyPendingPresentationOp(state, {kind: 'add', viewKey: 'v', localId: 'l1', message: userRow('l1', 'dup'), anchor: {kind: 'end'}});
  state = applyPendingPresentationOp(state, {kind: 'add', viewKey: 'v', localId: 'l2', message: userRow('l2', 'two'), anchor: pendingAnchorFor(rows)});
  const ids = list => mergePendingOverlays(list, state.v).map(row => row.id);
  assert.deepEqual(ids(rows), ['a', 'b', 'l1', 'l2']);
  assert.deepEqual(ids([userRow('z', 'z'), ...rows, replyRow('c', 'c')]), ['z', 'a', 'b', 'l1', 'l2', 'c']);
  assert.deepEqual(ids([userRow('q', 'q')]), ['q', 'l1', 'l2']);
  assert.deepEqual(pendingAnchorFor([]), {kind: 'start'});
  assert.deepEqual(pendingAnchorFor(undefined), {kind: 'end'});
  // Step 17: while live assistant content no canonical row holds is shown, the action goes last.
  assert.deepEqual(pendingAnchorFor(rows, true), {kind: 'end'});
  assert.deepEqual(pendingAnchorFor([], true), {kind: 'end'});
  state = applyPendingPresentationOp(state, {kind: 'add', viewKey: 'w', localId: 'l3', message: userRow('l3', 'first'), anchor: {kind: 'start'}});
  assert.deepEqual(mergePendingOverlays([replyRow('r', 'r')], state.w).map(row => row.id), ['l3', 'r']);
  // Unchanged ops keep identity (no re-render).
  assert.equal(applyPendingPresentationOp(state, {kind: 'remove', viewKey: 'v', localIds: ['nope']}), state);
  assert.equal(applyPendingPresentationOp(state, {kind: 'canonical', viewKey: 'none', ordinal: 3, retiredLocalIds: [], isPublished: () => true}), state);
  // The shared decision is evaluated once.
  let calls = 0;
  const decide = createPublicationDecision(() => {
    calls += 1;
    return calls === 1;
  });
  assert.equal(decide(), true);
  assert.equal(decide(), true);
  assert.equal(calls, 1);
});

test('App wiring (source, supplementary): one creation per action, both callbacks chains, both steer boundaries, shared publication decision, render merge', () => {
  const app = readFileSync(new URL('./App.tsx', import.meta.url), 'utf8');
  const pane = readFileSync(new URL('./components/ViewPane.tsx', import.meta.url), 'utf8');
  const hook = readFileSync(new URL('./use-active-transcript.ts', import.meta.url), 'utf8');
  const between = (start, end) => app.slice(app.indexOf(start), app.indexOf(end, app.indexOf(start)));

  const submit = between('const submitMessage = useCallback(', 'const attachToRun = useCallback(');
  assert.equal((submit.match(/createPendingInputAction\(\)/g) ?? []).length, 1);
  assert.equal((submit.match(/lifecycle\.enqueuePendingInput\(/g) ?? []).length, 1);
  assert.match(submit, /clientMessageId: inputAction\.clientMessageId/);
  assert.equal(/\[\.\.\.\(current\[sessionId\] \?\? \[\]\), userMessage\]/.test(submit), false, 'no canonical splice');
  assert.match(submit, /if \(error instanceof RunStartRejectedError\) \{\s*lifecycle\.failPendingInputRequest\(/);
  assert.equal((app.match(/failPendingInputRequest\(/g) ?? []).length, 1);
  const attach = between('const attachToRun = useCallback(', 'const activateView = useCallback(');
  for (const chain of [submit, attach]) {
    for (const [callback, method] of [
      ['onInputAccepted', 'noteInputAccepted'],
      ['onSteer', 'noteSteer'],
      ['onSteerState', 'noteSteerState'],
      ['onSteerDropped', 'noteSteerDropped'],
    ]) {
      assert.match(chain, new RegExp(`${callback}: event => \\{\\s*if \\(isOwnedStreamCallback\\(\\)\\) \\{[\\s\\S]*?lifecycle\\.${method}\\(sessionId, attemptId, event\\)`));
    }
  }

  // Both steer POSTs go through the one seam; the normal wait release posts no steer and makes no bubble.
  assert.equal((app.match(/steerSessionRun\(/g) ?? []).length, 1);
  assert.match(between('const sendSteerForView = useCallback(', 'const followUpWaitForView'), /sendOwnedSteer\(\{[\s\S]*steerSessionRun\(sessionRef, text, profile, signal, clientMessageId\)/);
  assert.match(between('const steerWaitForView = useCallback(', 'const releaseWaitForView'), /void sendSteerForView\(viewKey, target\.title, session\.sessionRef, steerMessage, profile, signal\)/);
  const release = between('const releaseWaitForView = useCallback(', 'const activeSessionIdRef');
  assert.match(release, /error\.status === 409 &&[\s\S]*await sendSteerForView\(/);
  assert.equal(release.indexOf('sendSteerForView(') > release.indexOf('releaseSessionRunWait('), true);

  // S16-R1 wiring: a settled stream records server-end evidence; failures go through the one classifier;
  // an accepted stop is not evidence, "no active run" is; the poll upgrades locally ended runs.
  const settledOf = chain => chain.slice(chain.indexOf('.then(result => {'), chain.indexOf('.catch(error => {'));
  // S16-R2: the submit settlement classifies idle by observed-run provenance; an attach starts from a listed turn.
  const submitSettled = settledOf(submit);
  assert.match(submitSettled, /const serverEnded = settledSubmitServerEnded\(\s*result,\s*lifecycle\.getViewState\(sessionId\)\?\.activeAttempt\?\.turnId,\s*\);/);
  assert.equal((submitSettled.match(/lifecycle\.noteRunTerminal\(/g) ?? []).length, (submitSettled.match(/\bserverEnded,/g) ?? []).length);
  assert.doesNotMatch(submitSettled, /serverEnded: true/);
  const attachSettled = settledOf(attach);
  assert.equal((attachSettled.match(/lifecycle\.noteRunTerminal\(/g) ?? []).length, (attachSettled.match(/serverEnded: true,/g) ?? []).length);
  for (const chain of [submit, attach]) {
    assert.match(chain, /\.catch\(error => \{[\s\S]*?lifecycle\.noteRunTerminal\(sessionId, attemptId, runStreamFailureTerminal\(error\)\);/);
  }
  const stop = between('const stopRun = useCallback(', 'const answerInteraction');
  assert.match(stop, /\(\) => detachStoppedView\('aborted', false\)/);
  // S16-R2: the established run is captured before the request; absence counts only for it at consumption.
  assert.ok(
    stop.indexOf('const establishedRun = captureEstablishedRun(') > -1 &&
      stop.indexOf('const establishedRun = captureEstablishedRun(') < stop.indexOf('void stopRunAfterConfirmation('),
  );
  assert.match(stop, /if \(!stopped\) \{[\s\S]*?detachStoppedView\(\s*'unknown',\s*absenceConfirmsEstablishedRun\(transcriptLifecycleRef\.current \?\? undefined, targetViewKey, establishedRun\),\s*\);/);
  assert.match(stop, /detachRun\(targetViewKey, \{outcome: 'unknown', retainPartialContent: true\}\);/);
  assert.match(app, /planServerEndConfirmations\(\s*lifecycle\.unconfirmedServerEndTurns\(\),\s*serverRunFor,\s*\)\) \{\s*lifecycle\.confirmRunServerEnd\(viewKeyEntry, turnId\);/);
  assert.match(app, /serverEnded: terminal\.serverEnded,/);
  assert.match(app, /\[activeRow, activeSession, activeViewKey, detachRun, listRows, rowSessions, runningViewKeys, sessions\]/);

  const commit = between('commitSnapshot: (snapshot, applyResult, ticket, commitHistory) => {', 'const loadTranscript = ');
  assert.match(commit, /const isPublished = createPublicationDecision\(\(\) => lifecycle\.isAppliedSnapshotCurrent\(ticket\)\);\s*setThreads\(current => \{\s*if \(!isPublished\(\)\)/);
  assert.match(commit, /lifecycle\.reconcilePendingSnapshot\(ticket, applyResult, messages, isPublished\);/);
  assert.match(app, /onPendingInputs: op => \{\s*setPendingInputPresentation\(current => applyPendingPresentationOp\(current, op\)\);/);
  assert.match(app, /pendingInputs=\{pendingInputPresentation\}/);
  assert.match(pane, /pendingInputs,\s*historyBlocks,\s*viewKey,/);
  assert.match(hook, /mergePendingOverlays\(canonicalMessages, pendingView\)/);
});

test('T-030 settings reach the one initiating overlay in both orders, before any provider frame, and never twice', () => {
  // Enqueue before accept: the existing overlay gains the settings through one queued presentation op.
  {
    const app = createAppHarness(['root:s1']);
    const view = 'root:s1';
    const {attemptId, action} = app.submit(view, 'hello');
    app.lifecycle.bindRunTurnId(view, attemptId, 'turn-1');
    app.flushReact();
    assert.equal(overlayOf(app, view)[0].message.settings, undefined);
    app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: action.clientMessageId, settings: PRIMARY}));
    assert.equal(app.queue.length > 0, true);
    app.flushReact();
    assert.equal(overlayOf(app, view).length, 1);
    assert.deepEqual(overlayOf(app, view)[0].message.settings, PRIMARY);
    assert.equal(overlayOf(app, view)[0].message.text, 'hello');
    // Replays (changed value, no settings, incomplete) neither emit an operation nor change the overlay.
    for (const replay of [{settings: OTHER_PRIMARY}, {}, {settings: {version: 1, scope: 'prepared_primary', provider: 'x'}}]) {
      app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: action.clientMessageId, ...replay}));
      app.flushReact();
      assert.deepEqual(overlayOf(app, view)[0].message.settings, PRIMARY);
    }
  }
  // Accept before enqueue: the add carries the settings already, from the entry, not the creation message.
  {
    const app = createAppHarness(['root:s1']);
    const view = 'root:s1';
    const {attemptId} = app.lifecycle.beginRunAttempt(view, {kind: 'submit'});
    app.lifecycle.bindRunTurnId(view, attemptId, 'turn-1');
    app.lifecycle.noteInputAccepted(view, attemptId, acceptance({settings: PRIMARY}));
    app.flushReact();
    assert.equal(app.react.presentation[view], undefined, 'no overlay exists before its creation');
    const action = createPendingInputAction({randomUUID: fixedUuid});
    const creation = pendingMessage(action.localId, 'hello');
    app.lifecycle.enqueuePendingInput(view, attemptId, {
      origin: 'initiating',
      localId: action.localId,
      message: creation,
      ...(action.clientMessageId === undefined ? {} : {clientMessageId: action.clientMessageId}),
      anchor: pendingAnchorFor(undefined),
    });
    app.flushReact();
    assert.deepEqual(overlayOf(app, view)[0].message.settings, PRIMARY);
    assert.equal(creation.settings, undefined, 'the caller\'s creation message is not mutated');
  }
});

test('T-030 the first exact acceptance decides, including no settings; contradictory or unproven markers admit none', () => {
  const run = (markers, enqueueFirst = true) => {
    const app = createAppHarness(['root:s1']);
    const view = 'root:s1';
    const {attemptId} = app.lifecycle.beginRunAttempt(view, {kind: 'submit'});
    app.lifecycle.bindRunTurnId(view, attemptId, 'turn-1');
    const add = () =>
      app.lifecycle.enqueuePendingInput(view, attemptId, {
        origin: 'initiating',
        localId: 'local-1',
        message: pendingMessage('local-1', 'hello'),
        clientMessageId: 'client-1',
        anchor: {kind: 'end'},
      });
    if (enqueueFirst) {
      add();
    }
    for (const marker of markers) {
      app.lifecycle.noteInputAccepted(view, attemptId, marker);
    }
    if (!enqueueFirst) {
      add();
    }
    app.flushReact();
    return overlayOf(app, view)[0].message.settings;
  };
  for (const enqueueFirst of [true, false]) {
    // No settings first: a later replay with settings does not fill it.
    assert.equal(run([acceptance({client_message_id: 'client-1'}), acceptance({client_message_id: 'client-1', settings: PRIMARY})], enqueueFirst), undefined);
    // Not proven by the marker itself: no visible row, or no persisted id.
    assert.equal(run([{turn_id: 'turn-1', has_message: false, settings: PRIMARY}], enqueueFirst), undefined);
    assert.equal(run([{turn_id: 'turn-1', has_message: true, settings: PRIMARY}], enqueueFirst), undefined);
    assert.equal(run([{turn_id: 'turn-1', client_message_id: 'client-1', settings: PRIMARY}], enqueueFirst), undefined);
    // A scope other than prepared_primary or an incomplete pair is not the admitted selection.
    assert.equal(run([acceptance({settings: {version: 1, scope: 'requested', provider: 'ollama', model: 'm'}})], enqueueFirst), undefined);
    assert.equal(run([acceptance({settings: {version: 1, scope: 'prepared_primary', model: 'm'}})], enqueueFirst), undefined);
    // A contradictory client identity does not admit, and the entry's own identity must agree.
    assert.equal(run([{turn_id: 'turn-1', client_message_id: 'client-1'}, acceptance({client_message_id: 'client-2', settings: PRIMARY})], enqueueFirst), undefined);
    assert.equal(run([acceptance({client_message_id: 'client-2', settings: PRIMARY})], enqueueFirst), undefined);
    // An identity-only frame first leaves the first exact acceptance to the later frame.
    assert.deepEqual(run([{turn_id: 'turn-1', client_message_id: 'client-1'}, acceptance({client_message_id: 'client-1', settings: PRIMARY})], enqueueFirst), PRIMARY);
    // A different turn or an unowned attempt never reaches the entry.
    assert.equal(run([acceptance({turn_id: 'turn-other', settings: PRIMARY})], enqueueFirst), undefined);
    // Conflicting client identity: the merged evidence is exact (client-1, o9) but nothing was decided, so
    // the first later marker that is itself exact and compatible is the first decision.
    const conflicting = [{turn_id: 'turn-1', client_message_id: 'client-1'}, acceptance({client_message_id: 'client-2', settings: OTHER_PRIMARY})];
    assert.equal(run(conflicting, enqueueFirst), undefined);
    assert.deepEqual(run([...conflicting, acceptance({client_message_id: 'client-1', settings: PRIMARY})], enqueueFirst), PRIMARY);
    assert.deepEqual(run([...conflicting, acceptance({settings: PRIMARY})], enqueueFirst), PRIMARY);
    // A compatible marker for another persisted row never decides; the right row still can.
    assert.deepEqual(run([...conflicting, acceptance({message_id: 'session-user-o8', client_message_id: 'client-1', settings: OTHER_PRIMARY}), acceptance({client_message_id: 'client-1', settings: PRIMARY})], enqueueFirst), PRIMARY);
    // Once decided, neither a decided omission, a changed value nor another row's marker fills or replaces.
    assert.equal(run([...conflicting, acceptance({client_message_id: 'client-1'}), acceptance({client_message_id: 'client-1', settings: PRIMARY})], enqueueFirst), undefined);
    assert.deepEqual(run([...conflicting, acceptance({client_message_id: 'client-1', settings: PRIMARY}), acceptance({client_message_id: 'client-1', settings: OTHER_PRIMARY}), acceptance({message_id: 'session-user-o8', client_message_id: 'client-1', settings: OTHER_PRIMARY})], enqueueFirst), PRIMARY);
  }
});

test('T-030 only the first settings decision queues an operation; omissions, other rows and changed values queue none', () => {
  const setup = () => {
    const app = createAppHarness(['root:s1']);
    const view = 'root:s1';
    const {attemptId, action} = app.submit(view, 'hello');
    app.lifecycle.bindRunTurnId(view, attemptId, 'turn-1');
    app.flushReact();
    return {app, view, attemptId, client: action.clientMessageId};
  };
  const queuedBy = (app, work) => {
    app.flushReact();
    const before = app.queue.length;
    work();
    return app.queue.length - before;
  };
  // A decided omission: later exact markers (any value, any row) queue nothing and fill nothing.
  {
    const {app, view, attemptId, client} = setup();
    app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: client}));
    app.flushReact();
    for (const replay of [{settings: PRIMARY}, {message_id: 'session-user-o8', settings: PRIMARY}]) {
      assert.equal(queuedBy(app, () => app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: client, ...replay}))), 0);
    }
    app.flushReact();
    assert.equal(overlayOf(app, view)[0].message.settings, undefined);
  }
  // A decided value: a different persisted row or a changed value queues nothing and replaces nothing.
  {
    const {app, view, attemptId, client} = setup();
    app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: client, settings: PRIMARY}));
    app.flushReact();
    for (const replay of [{message_id: 'session-user-o8', settings: OTHER_PRIMARY}, {settings: OTHER_PRIMARY}, {settings: PRIMARY}]) {
      assert.equal(queuedBy(app, () => app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: client, ...replay}))), 0);
    }
    app.flushReact();
    assert.deepEqual(overlayOf(app, view)[0].message.settings, PRIMARY);
  }
  // A contradictory exact marker queues nothing; the first compatible one queues exactly one operation.
  {
    const {app, view, attemptId, client} = setup();
    app.lifecycle.noteInputAccepted(view, attemptId, {turn_id: 'turn-1', client_message_id: client});
    assert.equal(queuedBy(app, () => app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: 'client-other', settings: OTHER_PRIMARY}))), 0);
    assert.equal(queuedBy(app, () => app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: client, settings: PRIMARY}))), 1);
    app.flushReact();
    assert.deepEqual(overlayOf(app, view)[0].message.settings, PRIMARY);
    assert.equal(queuedBy(app, () => app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: client, settings: PRIMARY}))), 0);
  }
});

test('T-030 settings stay with their own view and attempt; an attach without an overlay only refreshes', () => {
  const app = createAppHarness(['root:s1', 'root:s2']);
  const first = app.submit('root:s1', 'one');
  const second = app.submit('root:s2', 'two');
  app.lifecycle.bindRunTurnId('root:s1', first.attemptId, 'turn-1');
  app.lifecycle.bindRunTurnId('root:s2', second.attemptId, 'turn-2');
  app.flushReact();
  app.lifecycle.noteInputAccepted('root:s1', first.attemptId, acceptance({client_message_id: first.action.clientMessageId, settings: PRIMARY}));
  // A marker for the other view's turn, and one for a stale attempt, change nothing.
  app.lifecycle.noteInputAccepted('root:s2', second.attemptId, acceptance({settings: PRIMARY}));
  app.lifecycle.noteInputAccepted('root:s2', second.attemptId + 5, acceptance({turn_id: 'turn-2', settings: PRIMARY}));
  app.flushReact();
  assert.deepEqual(overlayOf(app, 'root:s1')[0].message.settings, PRIMARY);
  assert.equal(overlayOf(app, 'root:s2')[0].message.settings, undefined);
  // An unretained view is ignored entirely.
  app.retained.delete('root:s1');
  const queued = app.queue.length;
  app.lifecycle.noteInputAccepted('root:s1', first.attemptId, acceptance({settings: OTHER_PRIMARY}));
  assert.equal(app.queue.length, queued);

  // An attach with no overlay: no settings operation, only the existing refresh.
  const attach = createAppHarness(['root:t1']);
  const {attemptId} = attach.lifecycle.beginRunAttempt('root:t1', {kind: 'attach', turnId: 'turn-1'});
  attach.lifecycle.noteInputAccepted('root:t1', attemptId, acceptance({settings: PRIMARY}));
  assert.equal(attach.queue.filter(Boolean).length, 1, 'only the attempt operation is queued');
  assert.equal(attach.refreshes.length > 0, true, 'the existing refresh request is still made');
  attach.flushReact();
  assert.equal(attach.react.presentation['root:t1'], undefined);
});

test('T-030 the settings operation patches only an existing overlay and keeps its anchor and retirement', () => {
  const item = (localId, extra = {}) => ({localId, message: pendingMessage(localId, localId), anchor: {kind: 'after', messageId: 'a1'}, ...extra});
  const base = {'root:s1': {items: [item('l1'), item('l2', {retiredAtOrdinal: 3})], canonicalOrdinal: 1}};
  const patched = applyPendingPresentationOp(base, {kind: 'settings', viewKey: 'root:s1', localId: 'l2', settings: PRIMARY});
  const retired = patched['root:s1'].items[1];
  assert.deepEqual(retired.message.settings, PRIMARY);
  assert.equal(retired.retiredAtOrdinal, 3);
  assert.deepEqual(retired.anchor, {kind: 'after', messageId: 'a1'});
  assert.equal(patched['root:s1'].items[0].message.settings, undefined);
  // First gain only; unknown ids and unknown views create nothing.
  assert.equal(applyPendingPresentationOp(patched, {kind: 'settings', viewKey: 'root:s1', localId: 'l2', settings: OTHER_PRIMARY}), patched);
  assert.equal(applyPendingPresentationOp(base, {kind: 'settings', viewKey: 'root:s1', localId: 'gone', settings: PRIMARY}), base);
  assert.equal(applyPendingPresentationOp(base, {kind: 'settings', viewKey: 'root:other', localId: 'l1', settings: PRIMARY}), base);
  // A removed overlay is not resurrected by a late patch.
  const removed = applyPendingPresentationOp(base, {kind: 'remove', viewKey: 'root:s1', localIds: ['l1']});
  const late = applyPendingPresentationOp(removed, {kind: 'settings', viewKey: 'root:s1', localId: 'l1', settings: PRIMARY});
  assert.deepEqual(late['root:s1'].items.map(entry => entry.localId), ['l2']);
});

const PRIMARY_PAIR = 'ollama / qwen3:30b-a3b';
const TOOL_NAME = 'readfile';
const assistantRow = (id, text, {tool = false} = {}) => ({
  id, sender: 'assistant', text, timestamp: 't', status: 'complete',
  parts: [
    {type: 'text', text},
    ...(tool
      ? [{type: 'tool_call', callId: `call-${id}`, name: TOOL_NAME, arguments: '{"path":"a"}'},
         {type: 'tool_result', callId: `call-${id}`, status: 'success', output: 'ok'}]
      : []),
  ],
});
const occurrences = (text, needle) => text.split(needle).length - 1;
/** The pane's real row list (canonical rows plus overlays) rendered through the production ViewPane. */
const paneOf = (app, viewKey, overrides) =>
  rowRenderer.renderPane(viewKey, mergePendingOverlays(app.react.threads[viewKey] ?? [], app.react.presentation[viewKey]), overrides);
/** The recorded `Provider / Model` of every user row the pane renders, read from the same display helper the avatar tooltip uses. */
const recordedPairs = (app, viewKey) =>
  mergePendingOverlays(app.react.threads[viewKey] ?? [], app.react.presentation[viewKey])
    .filter(row => row.sender === 'user')
    .map(row => Object.fromEntries(historyDisplay(row).rows.map(r => [r.label, r.value])))
    .filter(rows => rows.Provider !== 'not recorded' && rows.Model !== 'not recorded')
    .map(rows => `${rows.Provider} / ${rows.Model}`);
/** The user bubble no longer prints the model or a disclosure: it lives only in the avatar tooltip. */
const assertNoBubbleLabel = text => {
  assert.equal(text.includes('Primary model'), false, 'no Primary model label in a bubble');
  assert.equal(text.includes('Details'), false, 'no Details disclosure in a bubble');
};
/** Number of user rows recording the expected pair; the rendered pane carries no label text. */
const labelCount = (app, viewKey) => {
  assertNoBubbleLabel(paneOf(app, viewKey));
  const pairs = recordedPairs(app, viewKey);
  assert.deepEqual(pairs.filter(pair => pair !== PRIMARY_PAIR), [], 'only the expected pair is recorded');
  return pairs.length;
};

test('T-030 the real snapshot publication keeps the overlay with its settings until the saved row is published', async () => {
  const app = createAppHarness(['root:s1']);
  const view = 'root:s1';
  const {attemptId, action} = app.submit(view, 'hello');
  app.flushReact();
  assert.equal(labelCount(app, view), 0, 'before acceptance: the optimistic row has no label');
  app.lifecycle.bindRunTurnId(view, attemptId, 'turn-1');
  app.lifecycle.noteInputAccepted(view, attemptId, acceptance({client_message_id: action.clientMessageId, settings: PRIMARY}));
  app.flushReact();
  assert.deepEqual(overlayOf(app, view)[0].message.settings, PRIMARY);
  assert.equal(labelCount(app, view), 1, 'accepted, before any provider frame: one label on the user row');

  // The saved row carries the same settings. The snapshot's own updaters are queued but React has not run
  // them; a newer marker then makes the real ticket check reject the canonical write.
  const saved = {...userRow('session-user-o9', 'hello'), settings: PRIMARY};
  const first = deferred();
  const run = app.snapshot(view, first);
  first.resolve(ok([saved]));
  assert.equal((await run).applied, true);
  app.lifecycle.noteSteer(view, attemptId, {turn_id: 'turn-1', sequence: 9, has_message: false, persisted_through: 1});
  app.flushReact();
  assert.equal(app.react.threads[view], undefined, 'the stale canonical write was rejected');
  assert.deepEqual(app.rendered(view), ['user:hello'], 'one row: the overlay');
  assert.deepEqual(overlayOf(app, view)[0].message.settings, PRIMARY, 'the rejected publication kept the settings');
  assert.equal(labelCount(app, view), 1, 'rejected publication: the same single label');

  // The next published snapshot leaves exactly the saved row, with the same settings.
  const next = deferred();
  const nextRun = app.snapshot(view, next);
  next.resolve(ok([saved, assistantRow('session-assistant-o10', 'answer', {tool: true}), assistantRow('session-assistant-o11', 'final')]));
  await nextRun;
  app.flushReact();
  assert.deepEqual(app.rendered(view), ['user:hello', 'assistant:answer', 'assistant:final']);
  assert.equal(app.react.presentation[view], undefined);
  const pane = paneOf(app, view);
  assert.equal(labelCount(app, view), 1, 'saved row plus assistant/tool rounds: the same single label, no leftover overlay');
  assert.equal(occurrences(pane, TOOL_NAME), 1, 'the saved tool work is rendered, independently of the label');
  const afterUser = pane.indexOf('answer');
  assert.ok(afterUser > 0, 'the assistant rows are rendered');
  assertNoBubbleLabel(pane);
  // The saved user row carries no turn ID, so its assistant rows follow it by position and show its recorded model;
  // the user bubble itself no longer prints it, so its presence in the pane comes from the assistant header.
  assert.ok(pane.includes('ollama') && pane.includes('qwen3:30b-a3b'), 'the assistant rows show the recorded model');
  const rows = mergePendingOverlays(app.react.threads[view], app.react.presentation[view]);
  assert.deepEqual(rows.map(row => row.id), ['session-user-o9', 'session-assistant-o10', 'session-assistant-o11']);
  assert.deepEqual(rows[0].settings, PRIMARY);

  // A fresh view with only the saved snapshot shows the same row and value, and has no overlay.
  const fresh = createAppHarness([view]);
  const fetched = deferred();
  const freshRun = fresh.snapshot(view, fetched);
  fetched.resolve(ok([saved]));
  await freshRun;
  fresh.flushReact();
  assert.equal(labelCount(fresh, view), 1, 'fresh snapshot load: the same label');
  const freshRows = mergePendingOverlays(fresh.react.threads[view], fresh.react.presentation[view]);
  assert.deepEqual(freshRows.map(row => [row.id, row.text]), [['session-user-o9', 'hello']]);
  assert.deepEqual(freshRows[0].settings, PRIMARY);
  assert.equal(fresh.react.presentation[view], undefined);
});

test('T-030 a direct run and a delegated target each show only their own recorded selection, never the next-run choice', async () => {
  const direct = 'root:s1';
  const target = 'root:t1';
  const app = createAppHarness([direct, target]);
  const DELEGATED = {version: 1, scope: 'prepared_primary', provider: 'anthropic', model: 'claude-target', reasoning: {effort: 'low'}};
  const DELEGATED_PAIR = 'anthropic / claude-target';
  // The pane's current choice for its next run differs from both recorded selections.
  const nextRun = {provider: 'NEXTPROV', model: 'NEXTMODEL', effortLabel: 'max'};
  const show = viewKey => {
    rowRenderer.takePaneTitleInputs();
    const text = paneOf(app, viewKey, nextRun);
    const titles = rowRenderer.takePaneTitleInputs();
    assert.equal(titles.length, 1);
    // The real pane gave the title helper the next-run choice, and the rows never saw it.
    assert.deepEqual([titles[0].provider, titles[0].model, titles[0].effort], ['NEXTPROV', 'NEXTMODEL', 'max']);
    assert.equal(/NEXTPROV|NEXTMODEL/.test(text), false, 'the next-run choice is not in any row');
    assertNoBubbleLabel(text);
    assert.ok(recordedPairs(app, viewKey).length <= 1, 'at most one recorded pair per pane');
    return text;
  };

  // Direct: an owned overlay accepted with the settings. Delegated: an attach with no local overlay.
  const {attemptId, action} = app.submit(direct, 'ask');
  app.lifecycle.bindRunTurnId(direct, attemptId, 'turn-1');
  const attach = app.lifecycle.beginRunAttempt(target, {kind: 'attach', turnId: 'turn-2'});
  app.lifecycle.noteInputAccepted(direct, attemptId, acceptance({client_message_id: action.clientMessageId, settings: PRIMARY}));
  app.lifecycle.noteInputAccepted(target, attach.attemptId, acceptance({turn_id: 'turn-2', message_id: 'session-user-o3', settings: DELEGATED}));
  app.flushReact();
  assert.equal(app.react.presentation[target], undefined, 'the delegated view has no local overlay');
  assert.equal(overlayOf(app, direct).length, 1);
  let directText = show(direct);
  let targetText = show(target);
  assert.deepEqual(recordedPairs(app, direct), [PRIMARY_PAIR]);
  assert.equal(directText.includes('anthropic'), false);
  assert.deepEqual(recordedPairs(app, target), [], 'the delegated view records nothing until its saved row is published');

  // The saved rows arrive through the real snapshot publication path, with the wire shape the browser sanitizes.
  const wireUser = (id, settings) => sanitizeMessageAnnotations({...userRow(id, 'ask'), parts: [{type: 'text', text: 'ask'}], settings});
  const publish = async (viewKey, rows) => {
    const def = deferred();
    const run = app.snapshot(viewKey, def);
    def.resolve(ok(rows));
    await run;
    app.flushReact();
  };
  await publish(direct, [wireUser('session-user-o9', PRIMARY), assistantRow('session-assistant-o10', 'answer', {tool: true})]);
  await publish(target, [wireUser('session-user-o3', DELEGATED), assistantRow('session-assistant-o4', 'target answer', {tool: true})]);
  assert.equal(app.react.presentation[direct], undefined);
  directText = show(direct);
  targetText = show(target);
  assert.deepEqual(recordedPairs(app, direct), [PRIMARY_PAIR]);
  assert.deepEqual(recordedPairs(app, target), [DELEGATED_PAIR]);
  assert.equal(directText.includes('anthropic'), false, 'the direct view never shows the delegated selection');
  assert.equal(targetText.includes('ollama'), false, 'the delegated view never shows the direct selection');
  assert.equal(occurrences(directText, TOOL_NAME), 1);
  assert.equal(occurrences(targetText, TOOL_NAME), 1);
});
