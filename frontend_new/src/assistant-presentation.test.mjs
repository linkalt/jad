import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {after, test} from 'node:test';

// Step 17 behavioral suite. Scenarios drive the production seams App consumes: `createTranscriptLifecycle`
// (attempts, terminals, server-end barriers; its `onPendingInputs` ops also own the assistant presentation),
// `executeTranscriptSnapshot` with deferred fetches, the pure presentation updaters and render selector of
// `assistant-presentation.ts`, the Step 16 pending overlays, and the real api.ts stream functions over a
// mocked fetch. React updaters are queued and run only on `flushReact`. App's stream callbacks and
// `.then/.catch/.finally` glue is mirrored (`runStream`); the source assertions at the end tie it to App.

const originalFetch = globalThis.fetch;
const responses = [];
globalThis.fetch = async () => {
  const response = responses.shift();
  assert.ok(response, 'unexpected API request');
  return typeof response === 'function' ? response() : response;
};
after(() => {
  globalThis.fetch = originalFetch;
});

const {attachSessionRun, runStreamFailureTerminal, stopSessionRun, streamSessionRun} = await import('./api.ts');
const {
  absenceConfirmsEstablishedRun,
  captureEstablishedRun,
  createTranscriptLifecycle,
  executeTranscriptSnapshot,
  noteDetachedRunTerminal,
  planQuietStreamTerminals,
  planServerEndConfirmations,
  settleRunCleanup,
  settledSubmitServerEnded,
} = await import('./transcript-lifecycle.ts');
const {stopRunAfterConfirmation} = await import('./stop-run.ts');
const {isRunOutcomeUnknown} = await import('./activity-notifications.ts');
const {
  EMPTY_PENDING_PRESENTATION,
  applyPendingPresentationOp,
  createPendingInputAction,
  createPublicationDecision,
  mergePendingOverlays,
  pendingAnchorFor,
} = await import('./pending-input-integration.ts');
const {
  EMPTY_ASSISTANT_PRESENTATION,
  applyAssistantPresentationOp,
  applyLifecycleOpToAssistant,
  selectAssistantRender,
} = await import('./assistant-presentation.ts');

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

function streamResponse(events) {
  return new Response(
    events.map(({event, data}) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`).join(''),
    {headers: {'Content-Type': 'text/event-stream'}},
  );
}

// Runs and streams a failing assertion left open are aborted and closed at the end, so the file never
// waits on their reconnects.
const openRuns = new Set();
const openStreams = new Set();
after(() => {
  for (const controller of openRuns) {
    controller.abort();
  }
  for (const close of openStreams) {
    close();
  }
});

/** A stream response whose body the test feeds frame by frame. */
function openStream() {
  const encoder = new TextEncoder();
  let controller;
  const body = new ReadableStream({
    start(c) {
      controller = c;
    },
  });
  const close = () => {
    if (openStreams.delete(close)) {
      controller.close();
    }
  };
  openStreams.add(close);
  return {
    response: new Response(body, {headers: {'Content-Type': 'text/event-stream'}}),
    send: (event, data) => controller.enqueue(encoder.encode(`event: ${event}\ndata: ${JSON.stringify(data)}\n\n`)),
    close,
  };
}

const VIEW = 'root:s1';
const RUN = {turn_id: 'turn-1', started_at: '2026-01-01T00:00:00.000Z', status: 'running'};
const userRow = (id, text, ui) => ({id, sender: 'user', text, timestamp: 't', ...(ui === undefined ? {} : {ui})});
const replyRow = (id, text, extra = {}) => ({id, sender: 'assistant', text, timestamp: 't', status: 'complete', ...extra});
const live = (text, extra = {}) => ({
  id: 'live-1',
  sender: 'assistant',
  text,
  timestamp: 't',
  parts: [{type: 'text', text}],
  status: 'complete',
  ...extra,
});
const ok = messages => ({kind: 'ok', value: {messages}, etag: undefined});
// Canonical metadata variants: optional `ui` present, absent and corrupt. Provenance (`responseIds`) is
// metadata-free and independent of them.
const UI_VARIANTS = [{turnId: 'turn-1', kind: 'assistant'}, undefined, {turnId: 7, kind: 'nope'}];
const withUi = (row, ui) => (ui === undefined ? row : {...row, ui});

/** App's per-view state around one lifecycle: queued React updaters and the snapshot commit seam. */
function createAppHarness(viewKeys = [VIEW]) {
  const retained = new Set(viewKeys);
  const refreshes = [];
  const queue = [];
  const react = {threads: {}, pending: EMPTY_PENDING_PRESENTATION, assistant: EMPTY_ASSISTANT_PRESENTATION};
  const lifecycle = createTranscriptLifecycle({
    etags: new Map(),
    isViewRetained: key => retained.has(key),
    onRequestRefresh: key => refreshes.push(key),
    // App's onPendingInputs: the same ops own the pending overlays and the assistant presentation.
    onPendingInputs: op => {
      queue.push(() => {
        react.pending = applyPendingPresentationOp(react.pending, op);
      });
      queue.push(() => {
        react.assistant = applyLifecycleOpToAssistant(react.assistant, op);
      });
    },
  });
  const presentAssistant = op =>
    queue.push(() => {
      react.assistant = applyAssistantPresentationOp(react.assistant, op);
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
  // App's commitSnapshot: one publication decision for threads, overlays and the assistant handoff.
  const commit = (viewKey, messages, applyResult, ticket) => {
    const isPublished = createPublicationDecision(() => lifecycle.isAppliedSnapshotCurrent(ticket));
    setThreads(current => (isPublished() ? {...current, [viewKey]: messages} : current));
    lifecycle.reconcilePendingSnapshot(ticket, applyResult, messages, isPublished);
    const terminal = lifecycle.getViewState(viewKey)?.lastTerminal;
    presentAssistant({
      kind: 'canonical',
      viewKey,
      messages,
      ...(terminal === undefined
        ? {}
        : {
            terminal: {
              attemptId: terminal.attemptId,
              outcome: terminal.outcome,
              retainPartialContent: terminal.retainPartialContent,
            },
          }),
      satisfiesServerEndBarrier: applyResult.satisfiesServerEndBarrier,
      isPublished,
    });
  };
  const snapshot = (viewKey, fetchDef, options = {}) =>
    executeTranscriptSnapshot({
      lifecycle,
      viewKey,
      isCancelled: () => false,
      fetchSnapshot: () => fetchDef.promise,
      prepareHistory: options.prepareHistory ?? (async () => ({ok: true})),
      commitSnapshot: (value, applyResult, ticket) => commit(viewKey, value.messages ?? [], applyResult, ticket),
    });
  /** Applies one full snapshot and flushes React; returns the execution outcome. */
  const applySnapshot = async (viewKey, messages) => {
    const fetched = deferred();
    const running = snapshot(viewKey, fetched);
    fetched.resolve(ok(messages));
    const result = await running;
    flushReact();
    return result;
  };
  /** What the pane shows: rows (canonical + overlays, suppressed) then the live row, as `sender:text`. */
  const rendered = viewKey => {
    const canonical = react.threads[viewKey] ?? [];
    const merged = mergePendingOverlays(canonical, react.pending[viewKey]);
    const selection = selectAssistantRender(canonical, merged, react.assistant[viewKey]);
    return [
      ...selection.rows.map(message => `${message.sender}:${message.text}`),
      ...(selection.liveMessage === null ? [] : [`live:${selection.liveMessage.text}`]),
    ];
  };
  const record = viewKey => react.assistant[viewKey];
  return {lifecycle, react, queue, flushReact, presentAssistant, setThreads, snapshot, applySnapshot, rendered, record, refreshes, retained};
}

/**
 * App's submitMessage/attachToRun around one real api.ts stream: begin the attempt, gate every callback
 * on controller + attempt ownership, route live frames through the owned presentation, settle with the
 * same terminal classification, and release the controller in `finally` without touching the content.
 */
function runStream(app, kind, {viewKey = VIEW, turnId = 'turn-1', withInput = false} = {}) {
  const lifecycle = app.lifecycle;
  const {attemptId} = lifecycle.beginRunAttempt(viewKey, kind === 'attach' ? {kind, turnId} : {kind});
  if (kind === 'submit' && withInput) {
    const action = createPendingInputAction();
    lifecycle.enqueuePendingInput(viewKey, attemptId, {
      origin: 'initiating',
      localId: action.localId,
      message: {id: action.localId, sender: 'user', text: 'question', timestamp: 't'},
      anchor: pendingAnchorFor(app.react.threads[viewKey], app.react.assistant[viewKey]?.message != null),
    });
  }
  const controller = new AbortController();
  openRuns.add(controller);
  const owns = () => !controller.signal.aborted && lifecycle.isAttemptCurrent(viewKey, attemptId);
  const options = {
    signal: controller.signal,
    onRun: run => {
      if (owns() && lifecycle.bindRunTurnId(viewKey, attemptId, run.turn_id).bound) {
        app.presentAssistant({kind: 'bind', viewKey, attemptId, turnId: run.turn_id});
      }
    },
    onInputAccepted: event => owns() && lifecycle.noteInputAccepted(viewKey, attemptId, event),
    onMessage: message => owns() && app.presentAssistant({kind: 'message', viewKey, attemptId, message}),
    onDelta: (messageId, index, append) =>
      owns() && app.presentAssistant({kind: 'delta', viewKey, attemptId, messageId, index, append}),
    onPart: (messageId, index, part) =>
      owns() && app.presentAssistant({kind: 'part', viewKey, attemptId, messageId, index, part}),
    onCompleted: message => owns() && app.presentAssistant({kind: 'message', viewKey, attemptId, message}),
  };
  const started = kind === 'attach' ? attachSessionRun('root', options) : streamSessionRun('root', 'question', options);
  let failure;
  const done = started
    .then(result => {
      if (!owns()) {
        return;
      }
      const serverEnded =
        kind === 'submit'
          ? settledSubmitServerEnded(result, lifecycle.getViewState(viewKey)?.activeAttempt?.turnId)
          : true;
      if (isRunOutcomeUnknown(result) || (kind === 'attach' && result.message === undefined)) {
        lifecycle.noteRunTerminal(viewKey, attemptId, {outcome: 'unknown', retainPartialContent: true, serverEnded});
        return;
      }
      lifecycle.noteRunTerminal(viewKey, attemptId, {
        outcome: 'completed',
        retainPartialContent: result.message === undefined || result.message.status === 'streaming',
        serverEnded,
      });
      if (result.message !== undefined) {
        app.presentAssistant({kind: 'message', viewKey, attemptId, message: result.message});
      } else {
        const text = 'The run completed without text output.';
        app.presentAssistant({
          kind: 'notice',
          viewKey,
          attemptId,
          message: {id: 'notice', sender: 'assistant', text, timestamp: 't', parts: [{type: 'text', text}], status: 'complete'},
        });
      }
    })
    .catch(error => {
      failure = error;
      if (owns()) {
        lifecycle.noteRunTerminal(viewKey, attemptId, runStreamFailureTerminal(error));
      }
    })
    .finally(() => {
      settleRunCleanup(lifecycle, {viewKey, attemptId, controllerOwned: true, aborted: controller.signal.aborted});
    });
  return {attemptId, controller, done: done.then(() => failure)};
}

const RESP = (ids, extra = {}) => ({responseIds: ids, ...extra});

test('lifetime: submit and attach keep the completed reply through finally until the post-end canonical publication; no aggregate ever enters threads; metadata on/off/corrupt', async () => {
  for (const kind of ['submit', 'attach']) {
    for (const ui of UI_VARIANTS) {
      const label = `${kind} ${JSON.stringify(ui)}`;
      const app = createAppHarness();
      await app.applySnapshot(VIEW, [userRow('u0', 'before'), replyRow('a0', 'before reply')]);
      const stream = openStream();
      responses.push(stream.response);
      const run = runStream(app, kind);
      stream.send('run', RUN);
      stream.send('ui.message', {message: live('ans', {status: 'streaming'})});
      stream.send('ui.delta', {id: 'live-1', index: 0, append: 'wer'});
      await settle();
      app.flushReact();
      assert.equal(app.rendered(VIEW).at(-1), 'live:answer', label);

      stream.send('completed', {message: live('answer')});
      stream.send('done', {});
      stream.close();
      await run.done;
      app.flushReact();
      // Controller released (finally ran): the content stays, and threads hold no local aggregate.
      assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'completed', label);
      assert.equal(app.rendered(VIEW).at(-1), 'live:answer', label);
      assert.deepEqual(app.react.threads[VIEW].map(row => row.id), ['u0', 'a0'], label);

      // The post-terminal (server-end) refresh with the persisted reply hands off: one copy.
      const persisted = [
        userRow('u0', 'before'),
        replyRow('a0', 'before reply'),
        userRow('u1', 'question'),
        withUi(replyRow('a1', 'answer'), ui),
      ];
      const result = await app.applySnapshot(VIEW, persisted);
      assert.equal(result.applyResult.satisfiesServerEndBarrier, true, label);
      assert.equal(app.record(VIEW), undefined, label);
      assert.deepEqual(app.rendered(VIEW), ['user:before', 'assistant:before reply', 'user:question', 'assistant:answer'], label);
      assert.deepEqual(app.react.threads[VIEW], persisted, label);
    }
  }
});

test('lifetime: a no-text completion shows a presentation-only notice that hides nothing and hands off on the post-end snapshot', async () => {
  const app = createAppHarness();
  responses.push(streamResponse([{event: 'run', data: RUN}, {event: 'done', data: {}}]));
  const run = runStream(app, 'submit');
  await run.done;
  app.flushReact();
  assert.equal(app.record(VIEW).notice, true);
  const rows = [userRow('u1', 'question'), replyRow('a1', 'tool only', {ui: {turnId: 'turn-1', kind: 'assistant'}, ...RESP(['resp-1'])})];
  app.setThreads(current => ({...current, [VIEW]: rows}));
  app.flushReact();
  assert.deepEqual(app.rendered(VIEW), ['user:question', 'assistant:tool only', 'live:The run completed without text output.']);
  assert.equal(app.record(VIEW).message.responseIds, undefined, 'no fabricated provenance');
  await app.applySnapshot(VIEW, rows);
  assert.equal(app.record(VIEW), undefined);
});

test('lifetime: failed partials survive cleanup, accepted stop, detach and confirmed end without content proof; whole-live coverage retires them; poll terminal reaches the handoff without finally', async () => {
  // Terminal SSE error (server-end evidence) on a partial: confirmed end alone does not prove the suffix.
  for (const ui of UI_VARIANTS) {
    const app = createAppHarness();
    const stream = openStream();
    responses.push(stream.response);
    const run = runStream(app, 'submit');
    stream.send('run', RUN);
    stream.send('ui.message', {message: live('part', {status: 'streaming', ...RESP(['resp-1'])})});
    stream.send('ui.delta', {id: 'live-1', index: 0, append: 'ial'});
    stream.send('error', {message: 'provider failed'});
    stream.close();
    await run.done;
    app.flushReact();
    assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.outcome, 'failed');
    const prefix = [userRow('u1', 'question'), withUi(replyRow('a1', 'part', RESP(['resp-1'])), ui)];
    const result = await app.applySnapshot(VIEW, prefix);
    assert.equal(result.applyResult.satisfiesServerEndBarrier, true);
    assert.deepEqual(app.rendered(VIEW).at(-1), 'live:partial', 'the unrepresented suffix is kept');
    assert.notEqual(app.record(VIEW), undefined);
  }

  // A settled failed partial whose every response is persisted is retired by coverage, not by a label.
  {
    const app = createAppHarness();
    const stream = openStream();
    responses.push(stream.response);
    const run = runStream(app, 'submit');
    stream.send('run', RUN);
    stream.send('ui.message', {message: live('done part', RESP(['resp-1', 'resp-2']))});
    stream.send('error', {message: 'provider failed'});
    stream.close();
    await run.done;
    await app.applySnapshot(VIEW, [userRow('u1', 'question'), replyRow('a1', 'done', RESP(['resp-1']))]);
    assert.notEqual(app.record(VIEW), undefined, 'partial coverage never retires the whole live message');
    await app.applySnapshot(VIEW, [userRow('u1', 'question'), replyRow('a1', 'done', RESP(['resp-1'])), replyRow('a2', 'part', RESP(['resp-2']))]);
    assert.equal(app.record(VIEW), undefined);
    assert.deepEqual(app.rendered(VIEW), ['user:question', 'assistant:done', 'assistant:part']);
  }

  // Accepted Stop and local detach: the controller goes, the partial stays (no server-end evidence).
  for (const origin of ['accepted stop', 'detach', 'aborted cleanup']) {
    const app = createAppHarness();
    const stream = openStream();
    responses.push(stream.response);
    const run = runStream(app, 'submit');
    stream.send('run', RUN);
    stream.send('ui.message', {message: live('working', {status: 'streaming'})});
    await settle();
    app.flushReact();
    const turns = new Map([[VIEW, 'turn-1']]);
    if (origin === 'accepted stop') {
      responses.push(Response.json({stop: {stopped: true, turn_id: 'turn-1'}}));
      await stopRunAfterConfirmation(
        () => stopSessionRun('root'),
        () => noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {outcome: 'aborted', retainPartialContent: true, serverEnded: false}),
      );
    } else if (origin === 'detach') {
      noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {outcome: 'unknown', retainPartialContent: true});
    }
    run.controller.abort();
    stream.close();
    await run.done;
    app.flushReact();
    assert.equal(app.rendered(VIEW).at(-1), 'live:working', origin);
    await app.applySnapshot(VIEW, [userRow('u1', 'question')]);
    assert.equal(app.rendered(VIEW).at(-1), 'live:working', origin);
    assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.serverEndFrontier, undefined, origin);
  }

  // A quiet stream: the poll's recognized completed status ends the run and the requested refresh hands
  // off, before (and without) the SSE finally.
  {
    const app = createAppHarness();
    const stream = openStream();
    responses.push(stream.response);
    const run = runStream(app, 'submit');
    stream.send('run', RUN);
    stream.send('ui.message', {message: live('quiet', {status: 'streaming'})});
    await settle();
    app.flushReact();
    const turns = new Map([[VIEW, 'turn-1']]);
    const [ended] = planQuietStreamTerminals(turns.entries(), () => ({...RUN, status: 'completed'}));
    app.refreshes.length = 0;
    noteDetachedRunTerminal(app.lifecycle, turns, VIEW, ended);
    run.controller.abort();
    assert.deepEqual(app.refreshes, [VIEW]);
    await app.applySnapshot(VIEW, [userRow('u1', 'question'), replyRow('a1', 'quiet reply')]);
    assert.equal(app.record(VIEW), undefined);
    assert.deepEqual(app.rendered(VIEW), ['user:question', 'assistant:quiet reply']);
    stream.close();
    await run.done;
  }
});

test('finality origins: local endings, Stop absence before binding and unobserved-start idle never authorize terminal-only deletion; established-run absence and later poll confirmation do, once', async () => {
  // A clean local completed terminal without server-end evidence: the local barrier is not enough.
  {
    const app = createAppHarness();
    const {attemptId} = app.lifecycle.beginRunAttempt(VIEW, {kind: 'submit'});
    app.lifecycle.bindRunTurnId(VIEW, attemptId, 'turn-1');
    app.presentAssistant({kind: 'message', viewKey: VIEW, attemptId, message: live('answer')});
    app.lifecycle.noteRunTerminal(VIEW, attemptId, {outcome: 'completed', retainPartialContent: false});
    const local = await app.applySnapshot(VIEW, [userRow('u1', 'question')]);
    assert.equal(local.applyResult.satisfiesTerminalBarrier, true);
    assert.equal(local.applyResult.satisfiesServerEndBarrier, false);
    assert.equal(app.rendered(VIEW).at(-1), 'live:answer');
    // A later poll confirms the same turn once; the snapshot that first observes it is stale-free only
    // when begun after the confirmation, and the handoff happens exactly once.
    const inFlight = deferred();
    const before = app.snapshot(VIEW, inFlight);
    const confirmations = planServerEndConfirmations(app.lifecycle.unconfirmedServerEndTurns(), () => ({...RUN, status: 'completed'}));
    assert.deepEqual(confirmations, [[VIEW, 'turn-1']]);
    for (const [viewKey, turnId] of confirmations) {
      app.lifecycle.confirmRunServerEnd(viewKey, turnId);
    }
    app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1');
    inFlight.resolve(ok([userRow('u1', 'question'), replyRow('a1', 'answer')]));
    assert.equal((await before).applied, false, 'a request begun before the confirmation is stale');
    app.flushReact();
    assert.equal(app.rendered(VIEW).at(-1), 'live:answer');
    await app.applySnapshot(VIEW, [userRow('u1', 'question'), replyRow('a1', 'answer')]);
    assert.equal(app.record(VIEW), undefined);
    assert.deepEqual(app.rendered(VIEW), ['user:question', 'assistant:answer']);
  }

  // Stop answered "no active run" before the start was bound: unknown and unconfirmed, partial kept.
  {
    const app = createAppHarness();
    const post = deferred();
    responses.push(() => post.promise);
    const run = runStream(app, 'submit');
    await settle();
    const turns = new Map();
    const established = captureEstablishedRun(app.lifecycle, VIEW);
    responses.push(Response.json({stop: {stopped: false}}));
    const stopped = await stopRunAfterConfirmation(() => stopSessionRun('root'), () => {});
    assert.equal(stopped, false);
    noteDetachedRunTerminal(app.lifecycle, turns, VIEW, {
      outcome: 'unknown',
      retainPartialContent: true,
      serverEnded: absenceConfirmsEstablishedRun(app.lifecycle, VIEW, established),
    });
    app.presentAssistant({kind: 'message', viewKey: VIEW, attemptId: run.attemptId, message: live('early')});
    run.controller.abort();
    post.resolve(streamResponse([]));
    await run.done;
    await app.applySnapshot(VIEW, []);
    assert.equal(app.lifecycle.getViewState(VIEW).lastTerminal.serverEndFrontier, undefined);
    assert.equal(app.rendered(VIEW).at(-1), 'live:early');
  }

  // Submit settled idle (App's classification, as after a reconnect; the stream frames are covered by
  // Step 16): without an observed run frame it is unconfirmed; with one it is confirmed, but the unknown
  // outcome still keeps unproven content until coverage.
  for (const observed of [false, true]) {
    const app = createAppHarness();
    const {attemptId} = app.lifecycle.beginRunAttempt(VIEW, {kind: 'submit'});
    if (observed) {
      app.lifecycle.bindRunTurnId(VIEW, attemptId, 'turn-1');
    }
    app.presentAssistant({kind: 'message', viewKey: VIEW, attemptId, message: live('maybe', RESP(['resp-1']))});
    const result = observed ? {idle: true, attached: true} : {idle: true};
    assert.equal(isRunOutcomeUnknown(result), true);
    app.lifecycle.noteRunTerminal(VIEW, attemptId, {
      outcome: 'unknown',
      retainPartialContent: true,
      serverEnded: settledSubmitServerEnded(result, app.lifecycle.getViewState(VIEW)?.activeAttempt?.turnId),
    });
    const applied = await app.applySnapshot(VIEW, [userRow('u1', 'question')]);
    assert.equal(applied.applyResult.satisfiesServerEndBarrier, observed);
    assert.equal(app.rendered(VIEW).at(-1), 'live:maybe');
    await app.applySnapshot(VIEW, [userRow('u1', 'question'), replyRow('a1', 'maybe', RESP(['resp-1']))]);
    assert.equal(app.record(VIEW), undefined, 'coverage proves the represented content persisted');
  }
});

test('overlap while running: exact suppression of only matching assistant rows; partial coverage keeps the live row; full settled coverage shows one copy and a later contribution reappears; metadata on/off/corrupt', async () => {
  for (const ui of UI_VARIANTS) {
    const label = String(JSON.stringify(ui));
    const app = createAppHarness();
    const prior = [userRow('u0', 'old q'), withUi(replyRow('a0', 'old reply', RESP(['resp-0'])), ui === undefined ? undefined : {...ui, turnId: 'turn-0'})];
    await app.applySnapshot(VIEW, prior);
    const stream = openStream();
    responses.push(stream.response);
    const run = runStream(app, 'attach');
    // Early attach: no live message yet suppresses nothing.
    await app.applySnapshot(VIEW, prior);
    assert.deepEqual(app.rendered(VIEW), ['user:old q', 'assistant:old reply'], label);

    stream.send('run', RUN);
    stream.send('ui.message', {message: live('one two', {...RESP(['resp-1', 'resp-2']), ui: {turnId: 'turn-1'}})});
    await settle();
    app.flushReact();
    // Steer-split canonical rows, first response persisted only: not wholly covered.
    const firstOnly = [...prior, userRow('u1', 'q'), withUi(replyRow('a1', 'one', RESP(['resp-1'])), ui), userRow('u2', 'steer')];
    await app.applySnapshot(VIEW, firstOnly);
    assert.deepEqual(app.rendered(VIEW), ['user:old q', 'assistant:old reply', 'user:q', 'user:steer', 'live:one two'], label);

    // Every response persisted (an empty first visible response included): one copy, canonical.
    const both = [
      ...prior,
      userRow('u1', 'q'),
      withUi(replyRow('a1', 'one', RESP(['resp-empty', 'resp-1'])), ui),
      userRow('u2', 'steer'),
      withUi(replyRow('a2', 'two', RESP(['resp-2'])), ui),
    ];
    await app.applySnapshot(VIEW, both);
    assert.deepEqual(app.rendered(VIEW), ['user:old q', 'assistant:old reply', 'user:q', 'assistant:one', 'user:steer', 'assistant:two'], label);
    assert.notEqual(app.record(VIEW), undefined, 'hiding a covered revision does not end the run');

    // An unattributed later delta defeats the stale proof: the live row reappears.
    stream.send('ui.delta', {id: 'live-1', index: 0, append: ' three'});
    await settle();
    app.flushReact();
    assert.equal(app.rendered(VIEW).at(-1), 'live:one two three', label);
    // Rows whose every response the live message carries stay represented by it.
    assert.equal(app.rendered(VIEW).includes('assistant:two'), false, label);
    stream.close();
    run.controller.abort();
    await run.done;
  }
});

test('old server: no ui and no responseIds — nothing is suppressed or covered while running; the confirmed successful final refresh converges to one copy', async () => {
  const app = createAppHarness();
  const stream = openStream();
  responses.push(stream.response);
  const run = runStream(app, 'submit');
  stream.send('run', RUN);
  stream.send('ui.message', {message: live('answer', {status: 'streaming'})});
  await settle();
  app.flushReact();
  await app.applySnapshot(VIEW, [userRow('u1', 'question'), replyRow('a1', 'answer')]);
  assert.deepEqual(app.rendered(VIEW), ['user:question', 'assistant:answer', 'live:answer']);
  stream.send('completed', {message: live('answer')});
  stream.send('done', {});
  stream.close();
  await run.done;
  await app.applySnapshot(VIEW, [userRow('u1', 'question'), replyRow('a1', 'answer')]);
  assert.deepEqual(app.rendered(VIEW), ['user:question', 'assistant:answer']);
  assert.equal(app.record(VIEW), undefined);
});

test('publication and revisions: 304/error/history failure, a rejected delayed canonical write and a revision queued before the handoff keep the content; new attempt, reset, disposal/reopen and another view are isolated', async () => {
  const ended = async (app, message = live('answer'), terminal = {outcome: 'completed', retainPartialContent: false, serverEnded: true}) => {
    const {attemptId} = app.lifecycle.beginRunAttempt(VIEW, {kind: 'submit'});
    app.lifecycle.bindRunTurnId(VIEW, attemptId, 'turn-1');
    app.presentAssistant({kind: 'bind', viewKey: VIEW, attemptId, turnId: 'turn-1'});
    app.presentAssistant({kind: 'message', viewKey: VIEW, attemptId, message});
    app.lifecycle.noteRunTerminal(VIEW, attemptId, terminal);
    app.flushReact();
    return attemptId;
  };
  // 304, fetch error and dependent-history failure apply nothing.
  {
    const app = createAppHarness();
    await ended(app);
    const notModified = deferred();
    const nm = app.snapshot(VIEW, notModified);
    notModified.resolve({kind: 'not-modified'});
    await nm;
    const failing = deferred();
    const failed = app.snapshot(VIEW, failing);
    failing.reject(new Error('offline'));
    await assert.rejects(failed);
    const history = deferred();
    const historyRun = app.snapshot(VIEW, history, {prepareHistory: async () => ({ok: false})});
    history.resolve(ok([replyRow('a1', 'answer')]));
    await historyRun;
    app.flushReact();
    assert.equal(app.rendered(VIEW).at(-1), 'live:answer');
  }
  // The canonical write is computed but rejected by React's later ticket check (a newer generation):
  // both updaters agree, the content stays; the next published snapshot hands off exactly once.
  {
    const app = createAppHarness();
    const attemptId = await ended(app, live('answer'), {outcome: 'completed', retainPartialContent: false});
    app.lifecycle.confirmRunServerEnd(VIEW, 'turn-1');
    const fetched = deferred();
    const running = app.snapshot(VIEW, fetched);
    fetched.resolve(ok([replyRow('a1', 'answer')]));
    assert.equal((await running).applyResult.satisfiesServerEndBarrier, true);
    app.lifecycle.noteSteer(VIEW, attemptId, {turn_id: 'turn-1', sequence: 1, has_message: false, persisted_through: 1});
    app.flushReact();
    assert.equal(app.react.threads[VIEW], undefined, 'the stale canonical write was rejected');
    assert.equal(app.rendered(VIEW).at(-1), 'live:answer');
    await app.applySnapshot(VIEW, [replyRow('a1', 'answer')]);
    assert.deepEqual(app.rendered(VIEW), ['assistant:answer']);
  }
  // Eager threads updater, late assistant updater: one decision.
  {
    const app = createAppHarness();
    const attemptId = await ended(app);
    const fetched = deferred();
    const running = app.snapshot(VIEW, fetched);
    fetched.resolve(ok([replyRow('a1', 'answer')]));
    await running;
    app.queue.shift()();
    app.lifecycle.noteSteer(VIEW, attemptId, {turn_id: 'turn-1', sequence: 1, has_message: false, persisted_through: 1});
    app.flushReact();
    assert.deepEqual(app.rendered(VIEW), ['assistant:answer'], 'published threads and retired live agree');
  }
  // A live revision queued before the handoff op invalidates the stale coverage proof.
  {
    const app = createAppHarness();
    const attemptId = await ended(app, live('a', RESP(['resp-1'])), {outcome: 'failed', retainPartialContent: true, serverEnded: true});
    const fetched = deferred();
    const running = app.snapshot(VIEW, fetched);
    app.presentAssistant({kind: 'delta', viewKey: VIEW, attemptId, messageId: 'live-1', index: 0, append: 'b'});
    fetched.resolve(ok([replyRow('a1', 'a', RESP(['resp-1']))]));
    await running;
    app.flushReact();
    assert.equal(app.rendered(VIEW).at(-1), 'live:ab');
  }
  // A new attempt begun before the delayed handoff is untouched by the old proof; old frames are ignored.
  {
    const app = createAppHarness();
    const old = await ended(app);
    const fetched = deferred();
    const running = app.snapshot(VIEW, fetched);
    fetched.resolve(ok([replyRow('a1', 'answer')]));
    await running;
    const {attemptId} = app.lifecycle.beginRunAttempt(VIEW, {kind: 'submit'});
    app.presentAssistant({kind: 'message', viewKey: VIEW, attemptId, message: live('newer')});
    app.presentAssistant({kind: 'message', viewKey: VIEW, attemptId: old, message: live('stale')});
    app.flushReact();
    assert.equal(app.record(VIEW).attemptId, attemptId);
    assert.equal(app.rendered(VIEW).at(-1), 'live:newer');
    const another = deferred();
    const anotherRun = app.snapshot(VIEW, another);
    another.resolve(ok([replyRow('a1', 'answer')]));
    await anotherRun;
    app.flushReact();
    assert.equal(app.rendered(VIEW).at(-1), 'live:newer', 'the old terminal never hands off the new owner');
  }
  // Reset/compaction invalidation and disposal/reopen clear only their view; late frames never recreate.
  {
    const app = createAppHarness([VIEW, 'root:s2']);
    const first = await ended(app, live('kept'), {outcome: 'failed', retainPartialContent: true});
    const other = app.lifecycle.beginRunAttempt('root:s2', {kind: 'submit'}).attemptId;
    app.presentAssistant({kind: 'message', viewKey: 'root:s2', attemptId: other, message: live('other')});
    app.flushReact();
    app.lifecycle.resetView(VIEW);
    app.presentAssistant({kind: 'message', viewKey: VIEW, attemptId: first, message: live('late')});
    app.flushReact();
    assert.equal(app.record(VIEW), undefined);
    assert.equal(app.rendered('root:s2').at(-1), 'live:other');
    app.retained.delete('root:s2');
    app.lifecycle.disposeViews(['root:s2']);
    app.retained.add('root:s2');
    app.presentAssistant({kind: 'delta', viewKey: 'root:s2', attemptId: other, messageId: 'live-1', index: 0, append: '!'});
    app.flushReact();
    assert.deepEqual(Object.keys(app.react.assistant), []);
  }
});

test('continued client-owned snapshots: an active submit keeps its pending bubble and live tail across pre-append snapshots and reconciles after the append', async () => {
  for (const ui of UI_VARIANTS) {
    const app = createAppHarness();
    await app.applySnapshot(VIEW, [userRow('u0', 'before')]);
    const stream = openStream();
    responses.push(stream.response);
    const run = runStream(app, 'submit', {withInput: true});
    stream.send('run', RUN);
    stream.send('ui.message', {message: live('draft', {status: 'streaming', ui: {turnId: 'turn-1'}})});
    await settle();
    const preAppend = await app.applySnapshot(VIEW, [userRow('u0', 'before')]);
    assert.equal(preAppend.applied, true, 'a client-owned active run is no longer skipped');
    assert.deepEqual(app.rendered(VIEW), ['user:before', 'user:question', 'live:draft']);
    // Persisted assistant progress of the same turn (with ui) is represented by the live row only.
    stream.send('input', {turn_id: 'turn-1', has_message: true, message_id: 'u1'});
    await settle();
    await app.applySnapshot(VIEW, [userRow('u0', 'before'), userRow('u1', 'question'), withUi(replyRow('a1', 'dra'), ui)]);
    const tail = app.rendered(VIEW);
    assert.deepEqual(tail.slice(0, 2), ['user:before', 'user:question']);
    assert.equal(tail.at(-1), 'live:draft');
    assert.equal(tail.filter(row => row === 'user:question').length, 1, 'the bubble reconciled with its persisted row');
    stream.close();
    run.controller.abort();
    await run.done;
  }
});

test('a follow-up submitted before the previous reply is canonical follows that reply once it publishes', async () => {
  const app = createAppHarness();
  await app.applySnapshot(VIEW, [userRow('u1', 'first')]);
  responses.push(streamResponse([
    {event: 'run', data: RUN},
    {event: 'completed', data: {message: live('first reply')}},
    {event: 'done', data: {}},
  ]));
  await runStream(app, 'submit').done;
  app.flushReact();
  assert.equal(app.rendered(VIEW).at(-1), 'live:first reply');
  const post = deferred();
  responses.push(() => post.promise);
  const next = runStream(app, 'submit', {withInput: true});
  app.flushReact();
  await app.applySnapshot(VIEW, [userRow('u1', 'first'), replyRow('a1', 'first reply')]);
  assert.deepEqual(app.rendered(VIEW), ['user:first', 'assistant:first reply', 'user:question']);
  next.controller.abort();
  post.resolve(streamResponse([]));
  await next.done;
});

test('App/hook/pane wiring (source, supplementary): one owned presentation, no live clearing on release, no canonical aggregate, shared publication decision, retained render without spinner', () => {
  const app = readFileSync(new URL('./App.tsx', import.meta.url), 'utf8');
  const pane = readFileSync(new URL('./components/ViewPane.tsx', import.meta.url), 'utf8');
  const hook = readFileSync(new URL('./use-active-transcript.ts', import.meta.url), 'utf8');
  const between = (start, end) => app.slice(app.indexOf(start), app.indexOf(end, app.indexOf(start)));

  assert.doesNotMatch(app, /streamingMessagesByView|setStreamingMessageForView|shouldSkipTranscriptLoad/);
  assert.match(app, /onPendingInputs: op => \{[\s\S]*?setAssistantPresentationByView\(current => applyLifecycleOpToAssistant\(current, op\)\);/);
  const submit = between('const submitMessage = useCallback(', 'const attachToRun = useCallback(');
  const attach = between('const attachToRun = useCallback(', 'const activateView = useCallback(');
  for (const chain of [submit, attach]) {
    for (const callback of ['onMessage', 'onCompleted']) {
      assert.match(chain, new RegExp(`${callback}: message => \\{\\s*if \\(isOwnedStreamCallback\\(\\)\\) \\{\\s*presentAssistant\\(\\{kind: 'message', viewKey: sessionId, attemptId, message\\}\\);`));
    }
    assert.match(chain, /presentAssistant\(\{kind: 'delta', viewKey: sessionId, attemptId, messageId, index, append\}\)/);
    assert.match(chain, /presentAssistant\(\{kind: 'part', viewKey: sessionId, attemptId, messageId, index, part\}\)/);
    assert.match(chain, /\.bound\) \{\s*return;\s*\}\s*presentAssistant\(\{kind: 'bind', viewKey: sessionId, attemptId, turnId: run\.turn_id\}\);/);
    const settled = chain.slice(chain.indexOf('.then(result => {'), chain.indexOf('.catch(error => {'));
    assert.doesNotMatch(settled, /setThreads\(/, 'no live aggregate in canonical threads');
    assert.match(settled, /presentAssistant\(\{kind: 'message', viewKey: sessionId, attemptId, message: result\.message\}\);/);
    const finallyAt = chain.indexOf('.finally(() => {');
    const cleanup = chain.slice(finallyAt, chain.indexOf('refreshSessionsRef.current?.();', finallyAt));
    assert.doesNotMatch(cleanup, /presentAssistant|setAssistantPresentationByView/);
  }
  assert.match(submit, /kind: 'notice',/);
  const detach = between('const detachRun = useCallback(', 'const stopRun = useCallback(');
  assert.doesNotMatch(detach, /presentAssistant|setAssistantPresentationByView/);
  const commit = between('commitSnapshot: (snapshot, applyResult, ticket, commitHistory) => {', 'const loadTranscript = ');
  assert.match(commit, /lifecycle\.reconcilePendingSnapshot\(ticket, applyResult, messages, isPublished\);[\s\S]*?const terminal = lifecycle\.getViewState\(uiId\)\?\.lastTerminal;[\s\S]*?kind: 'canonical',[\s\S]*?satisfiesServerEndBarrier: applyResult\.satisfiesServerEndBarrier,\s*isPublished,/);
  // Interactions come only from an own running run, never from a retained ended message.
  assert.equal((app.match(/runningViewKeys\.has\((?:key|target\.viewKey)\)\s*\?\s*assistantPresentation(?:ByView\[target\.viewKey\])?\?\.message\?\.pending/g) ?? []).length, 2);
  assert.match(app, /assistantPresentation=\{pane\.assistantPresentation\}/);
  // Both creation boundaries anchor after live content that is not canonical yet.
  assert.equal((app.match(/pendingAnchorFor\(\s*threadsRef\.current\[(?:viewKey|sessionId)\],\s*assistantPresentationRef\.current\[(?:viewKey|sessionId)\]\?\.message != null,\s*\)/g) ?? []).length, 2);

  assert.match(hook, /selectAssistantRender\(canonicalMessages, threadMessages, assistantPresentation\)/);
  assert.doesNotMatch(hook, /suppressAttachedRunTranscriptTail/);
  assert.match(pane, /\(\(isLive && liveMessage !== null\) \|\|\s*\(isRunning && \(!isLive \|\| hasLiveAttachedRun\) && !liveCovered\)\)/);
  assert.match(pane, /isRunning=\{isStreaming\}/);
});
