import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';

import {createCoalescedRefresh} from './coalesced-refresh.ts';
import {
  createTranscriptLifecycle,
  currentViewOperationOwner,
  drainRequestedTranscripts,
  executeTranscriptSnapshot,
  noteDetachedRunTerminal,
  planQuietStreamTerminals,
  runOwnedViewOperation,
  settleRunCleanup,
} from './transcript-lifecycle.ts';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return {promise, resolve, reject};
}

const flushMicrotasks = () => new Promise(resolve => setImmediate(resolve));

test('stale pre-submit, attach-replacement, stalled-history, reverse-resolution, 304/error, ABA dispose/reopen, and queued React apply checks', async () => {
  const viewA = 'root:s1';
  const retained = new Set([viewA]);
  const etags = new Map([[viewA, '"etag-initial"']]);
  const lifecycle = createTranscriptLifecycle({
    etags,
    isViewRetained: key => retained.has(key),
  });

  const committedThreads = new Map();
  const committedHistory = new Map();
  const hydrated = new Set();

  const startSnapshot = (fetchDef, historyDef, options = {}) => {
    const isCancelled = options.isCancelled ?? (() => false);
    return executeTranscriptSnapshot({
      lifecycle,
      viewKey: options.viewKey ?? viewA,
      isCancelled,
      fetchSnapshot: async etag => {
        options.seenEtags?.push(etag);
        return fetchDef.promise;
      },
      prepareHistory: async (snapshot, isStillCurrent) => {
        options.onEnterHistory?.(snapshot, isStillCurrent);
        const prep = await historyDef.promise;
        if (!prep.ok || !isStillCurrent()) {
          return {ok: false};
        }
        return {
          ok: true,
          commitHistory: () => {
            committedHistory.set(options.viewKey ?? viewA, prep.history);
          },
        };
      },
      commitSnapshot: (snapshot, applyResult, ticket, commitHistory) => {
        commitHistory?.();
        committedThreads.set(options.viewKey ?? viewA, {
          messages: snapshot.messages,
          ticket,
          applyResult,
        });
        if (applyResult.allowHydrate) {
          hydrated.add(options.viewKey ?? viewA);
        }
      },
    });
  };

  // 1. Pre-submit snapshot in flight -> submit starts -> stale snapshot must not enter history or mutate state.
  const fPreSubmit = deferred();
  const hPreSubmit = deferred();
  let enteredHistoryPreSubmit = false;
  const pPreSubmit = startSnapshot(fPreSubmit, hPreSubmit, {
    onEnterHistory: () => {
      enteredHistoryPreSubmit = true;
    },
  });
  const submitAttempt = lifecycle.beginRunAttempt(viewA, {kind: 'submit'});
  assert.equal(etags.has(viewA), false);
  fPreSubmit.resolve({kind: 'ok', value: {messages: [{id: 'stale-pre-submit'}]}, etag: '"etag-stale"'});
  hPreSubmit.resolve({ok: true, history: ['stale-hist']});
  const rPreSubmit = await pPreSubmit;
  assert.equal(rPreSubmit.applied, false);
  assert.equal(enteredHistoryPreSubmit, false);
  assert.equal(committedThreads.has(viewA), false);
  assert.equal(committedHistory.has(viewA), false);
  assert.equal(etags.has(viewA), false);
  assert.equal(hydrated.has(viewA), false);

  // 2. Attach replacement clears pre-existing ETag and invalidates prior in-flight request.
  etags.set(viewA, '"etag-before-attach"');
  const fBeforeAttach = deferred();
  const hBeforeAttach = deferred();
  const pBeforeAttach = startSnapshot(fBeforeAttach, hBeforeAttach);
  const attachAttempt = lifecycle.beginRunAttempt(viewA, {kind: 'attach', turnId: 't-attach'});
  assert.equal(attachAttempt.clearEtag, true);
  assert.equal(etags.has(viewA), false);
  assert.equal(lifecycle.needsUnconditional(viewA), true);
  fBeforeAttach.resolve({kind: 'ok', value: {messages: [{id: 'pre-attach'}]}, etag: '"etag-bad"'});
  hBeforeAttach.resolve({ok: true, history: ['bad']});
  assert.equal((await pBeforeAttach).applied, false);
  assert.equal(lifecycle.needsUnconditional(viewA), true);

  // 3. Stalled history (including etag === null branch) rejected when reset occurs mid-history.
  const fHistStall = deferred();
  const hHistStall = deferred();
  let historyResetCommitRan = false;
  const pHistStall = executeTranscriptSnapshot({
    lifecycle,
    viewKey: viewA,
    isCancelled: () => false,
    fetchSnapshot: async () => fHistStall.promise,
    prepareHistory: async (_snapshot, isStillCurrent) => {
      await hHistStall.promise;
      if (!isStillCurrent()) {
        return {ok: false};
      }
      return {
        ok: true,
        commitHistory: () => {
          historyResetCommitRan = true;
          committedHistory.set(viewA, {etag: null, messages: []});
        },
      };
    },
    commitSnapshot: (_snapshot, _applyResult, _ticket, commitHistory) => {
      commitHistory?.();
      committedThreads.set(viewA, {messages: [{id: 'stale-hist-branch'}]});
    },
  });
  fHistStall.resolve({kind: 'ok', value: {messages: [{id: 'hist-stall'}], history: {etag: null}}, etag: '"etag-hs"'});
  await Promise.resolve();
  lifecycle.resetView(viewA);
  hHistStall.resolve();
  assert.equal((await pHistStall).applied, false);
  assert.equal(historyResetCommitRan, false);
  assert.equal(committedHistory.has(viewA), false);
  assert.equal(committedThreads.has(viewA), false);
  assert.equal(etags.has(viewA), false);

  // 4. Dependent history failure leaves freshness pending and does not acknowledge terminal barrier.
  const termAttempt = lifecycle.beginRunAttempt(viewA, {kind: 'attach', turnId: 't-term'});
  lifecycle.noteRunTerminal(viewA, termAttempt.attemptId, {
    turnId: 't-term',
    outcome: 'completed',
  });
  const fHistFail = deferred();
  const hHistFail = deferred();
  const pHistFail = startSnapshot(fHistFail, hHistFail);
  fHistFail.resolve({kind: 'ok', value: {messages: [{id: 'm1'}]}, etag: '"etag-never"'});
  hHistFail.resolve({ok: false});
  assert.equal((await pHistFail).applied, false);
  assert.equal(lifecycle.needsUnconditional(viewA), true);
  assert.equal(etags.has(viewA), false);

  // 5. Reverse request resolution: req1 starts, req2 starts and fails, req1 finishes last -> req1 rejected.
  const fReq1 = deferred();
  const hReq1 = deferred();
  const pReq1 = startSnapshot(fReq1, hReq1);
  const fReq2 = deferred();
  const hReq2 = deferred();
  const pReq2 = startSnapshot(fReq2, hReq2);
  fReq2.reject(new Error('network error'));
  await assert.rejects(() => pReq2, /network error/);
  fReq1.resolve({kind: 'ok', value: {messages: [{id: 'old-req1'}]}, etag: '"etag-req1"'});
  hReq1.resolve({ok: true, history: ['h1']});
  assert.equal((await pReq1).applied, false);
  assert.equal(lifecycle.needsUnconditional(viewA), true);
  assert.equal(etags.has(viewA), false);

  // 6. 304 Not Modified never satisfies terminal barrier or remembers ETag, then fresh 200 succeeds.
  const f304 = deferred();
  const p304 = startSnapshot(f304, deferred());
  f304.resolve({kind: 'not-modified', etag: '"etag-304"'});
  assert.equal((await p304).applied, false);
  assert.equal(lifecycle.needsUnconditional(viewA), true);
  assert.equal(etags.has(viewA), false);

  const f200 = deferred();
  const h200 = deferred();
  const seenEtags = [];
  const p200 = startSnapshot(f200, h200, {seenEtags});
  f200.resolve({kind: 'ok', value: {messages: [{id: 'm-fresh'}]}, etag: '"etag-fresh"'});
  h200.resolve({ok: true, history: ['fresh-hist']});
  const r200 = await p200;
  assert.equal(r200.applied, true);
  assert.deepEqual(seenEtags, [undefined]);
  assert.equal(etags.get(viewA), '"etag-fresh"');
  assert.equal(lifecycle.needsUnconditional(viewA), false);
  assert.equal(r200.applyResult.satisfiesTerminalBarrier, true);
  assert.equal(r200.applyResult.canonicalHandoffEligible, true);

  // 7. Queued React apply ownership re-check: applied ticket becomes stale if reset/submit runs before updater flushes.
  assert.equal(lifecycle.isAppliedSnapshotCurrent(r200.ticket), true);
  lifecycle.beginRunAttempt(viewA, {kind: 'submit'});
  assert.equal(lifecycle.isAppliedSnapshotCurrent(r200.ticket), false);

  // 8. Close/dispose and reopen same viewKey (ABA guard) + cancelled effect teardown.
  const fBeforeDispose = deferred();
  const hBeforeDispose = deferred();
  const pBeforeDispose = startSnapshot(fBeforeDispose, hBeforeDispose);
  retained.delete(viewA);
  lifecycle.disposeViews([viewA]);
  retained.add(viewA);
  const fReopened = deferred();
  const hReopened = deferred();
  const pReopened = startSnapshot(fReopened, hReopened);

  fBeforeDispose.resolve({kind: 'ok', value: {messages: [{id: 'aba-old'}]}, etag: '"etag-aba-old"'});
  hBeforeDispose.resolve({ok: true, history: []});
  assert.equal((await pBeforeDispose).applied, false);

  fReopened.resolve({kind: 'ok', value: {messages: [{id: 'reopened'}]}, etag: '"etag-reopened"'});
  hReopened.resolve({ok: true, history: ['reopened-hist']});
  const rReopened = await pReopened;
  assert.equal(rReopened.applied, true);
  assert.equal(committedThreads.get(viewA).messages[0].id, 'reopened');
  assert.equal(etags.get(viewA), '"etag-reopened"');

  // Cancelled effect cannot write after replacement effect runs.
  let oldEffectCancelled = false;
  const fCancelled = deferred();
  const hCancelled = deferred();
  const pCancelled = startSnapshot(fCancelled, hCancelled, {
    isCancelled: () => oldEffectCancelled,
  });
  oldEffectCancelled = true;
  fCancelled.resolve({kind: 'ok', value: {messages: [{id: 'cancelled-write'}]}, etag: '"etag-cancelled"'});
  hCancelled.resolve({ok: true, history: []});
  assert.equal((await pCancelled).applied, false);
  assert.equal(committedThreads.get(viewA).messages[0].id, 'reopened');
  assert.equal(etags.get(viewA), '"etag-reopened"');
  assert.notEqual(submitAttempt.attemptId, attachAttempt.attemptId);
});

test('adjacent full-message, older-page, and session-list guards isolate partial operations without advancing snapshot ordinals', async () => {
  const viewA = 'root:s1';
  const viewB = 'root:s2';
  const retained = new Set([viewA, viewB]);
  const lifecycle = createTranscriptLifecycle({
    isViewRetained: key => retained.has(key),
  });

  // Start a full snapshot on viewA, then capture partial-operation incarnation & list guards.
  const fSnap = deferred();
  const hSnap = deferred();
  const pSnap = executeTranscriptSnapshot({
    lifecycle,
    viewKey: viewA,
    isCancelled: () => false,
    fetchSnapshot: async () => fSnap.promise,
    prepareHistory: async () => {
      await hSnap.promise;
      return {ok: true};
    },
    commitSnapshot: () => {},
  });

  const partialIncarnation = lifecycle.ensureIncarnation(viewA);
  assert.equal(lifecycle.isIncarnationCurrent(viewA, partialIncarnation), true);

  // Capturing/ensuring partial incarnation must NOT supersede the in-flight full snapshot!
  const listGuardB = lifecycle.captureListGuard(viewB);
  assert.equal(lifecycle.canApplyListMessages(viewB, listGuardB), true);

  fSnap.resolve({kind: 'ok', value: {messages: [{id: 'snap-ok'}]}, etag: '"e1"'});
  hSnap.resolve();
  assert.equal((await pSnap).applied, true);

  // List write on viewA captured before snap applied is blocked because lastAppliedRequestOrdinal advanced.
  const listGuardBeforeSnap = {incarnation: partialIncarnation, lastAppliedRequestOrdinal: 0};
  assert.equal(lifecycle.canApplyListMessages(viewA, listGuardBeforeSnap), false);

  // List write on idle viewB captured before submit is blocked once submit starts on viewB.
  const listGuardBeforeSubmitB = lifecycle.captureListGuard(viewB);
  const subB = lifecycle.beginRunAttempt(viewB, {kind: 'submit'});
  assert.equal(lifecycle.canApplyListMessages(viewB, listGuardBeforeSubmitB), false);
  assert.equal(lifecycle.isIncarnationCurrent(viewA, partialIncarnation), true);

  // Partial incarnation on viewA is invalidated by resetView / disposeViews.
  lifecycle.resetView(viewA);
  assert.equal(lifecycle.isIncarnationCurrent(viewA, partialIncarnation), false);

  // After terminal + fresh snapshot on viewB, a newly captured list guard allows idle list writes again.
  lifecycle.noteRunTerminal(viewB, subB.attemptId, {outcome: 'completed'});
  assert.equal(lifecycle.canApplyListMessages(viewB, lifecycle.captureListGuard(viewB)), false);
  await executeTranscriptSnapshot({
    lifecycle,
    viewKey: viewB,
    isCancelled: () => false,
    fetchSnapshot: async () => ({kind: 'ok', value: {messages: []}, etag: '"eb"'}),
    prepareHistory: async () => ({ok: true}),
    commitSnapshot: () => {},
  });
  assert.equal(lifecycle.canApplyListMessages(viewB, lifecycle.captureListGuard(viewB)), true);
});

test('multi-view/profile isolation, same-sessionRef pane disposal isolation, and delayed old-attempt callback rejection', async () => {
  const masterView = 'root:s1';
  const profileView = 'root:s1\u0000fast';
  const retained = new Set([masterView, profileView]);
  const etags = new Map([[masterView, '"m0"'], [profileView, '"p0"']]);
  const lifecycle = createTranscriptLifecycle({
    etags,
    isViewRetained: key => retained.has(key),
  });

  const m1 = lifecycle.beginRunAttempt(masterView, {kind: 'submit'});
  const p1 = lifecycle.beginRunAttempt(profileView, {kind: 'submit'});
  assert.equal(lifecycle.bindRunTurnId(masterView, m1.attemptId, 'turn-m1').bound, true);
  assert.equal(lifecycle.bindRunTurnId(profileView, p1.attemptId, 'turn-p1').bound, true);

  // Idempotent onRun replay keeps attempt; conflicting turnId is rejected.
  assert.deepEqual(lifecycle.bindRunTurnId(masterView, m1.attemptId, 'turn-m1'), {
    state: lifecycle.getState(),
    bound: true,
    changed: false,
  });
  assert.equal(lifecycle.bindRunTurnId(masterView, m1.attemptId, 'turn-conflict').bound, false);

  // Disposing profileView (same sessionRef) must not affect masterView.
  retained.delete(profileView);
  lifecycle.disposeViews([profileView]);
  assert.equal(lifecycle.isAttemptCurrent(profileView, p1.attemptId), false);
  assert.equal(lifecycle.isAttemptCurrent(masterView, m1.attemptId), true);

  // Replace masterView with a newer run m2: delayed callbacks/terminal/finally from m1 cannot mutate m2.
  const m2 = lifecycle.beginRunAttempt(masterView, {kind: 'submit'});
  assert.equal(lifecycle.isAttemptCurrent(masterView, m1.attemptId), false);
  assert.equal(lifecycle.bindRunTurnId(masterView, m1.attemptId, 'turn-m1-late').bound, false);
  const staleTerm = lifecycle.noteRunTerminal(masterView, m1.attemptId, {
    turnId: 'turn-m1',
    outcome: 'completed',
  });
  assert.equal(staleTerm.ignored, true);
  assert.equal(lifecycle.bindRunTurnId(masterView, m2.attemptId, 'turn-m2').bound, true);
  assert.equal(lifecycle.getViewState(masterView)?.activeAttempt?.turnId, 'turn-m2');
});

test('attach clears pre-input ETag, allows continued snapshots after early hydration, and client-owned active runs snapshot too', async () => {
  const attachedView = 'root:attached';
  const ownedView = 'root:owned';
  const retained = new Set([attachedView, ownedView]);
  const etags = new Map([[attachedView, '"pre-input-etag"']]);
  const lifecycle = createTranscriptLifecycle({
    etags,
    isViewRetained: key => retained.has(key),
  });

  // Attach seeds unconditional snapshot by clearing pre-input ETag.
  lifecycle.beginRunAttempt(attachedView, {kind: 'attach', turnId: 'turn-att'});
  assert.equal(etags.has(attachedView), false);
  assert.equal(lifecycle.needsUnconditional(attachedView), true);

  const seenEtags = [];
  let persisted = [];
  const hydrated = new Set();

  // First snapshot (early, no input yet).
  await executeTranscriptSnapshot({
    lifecycle,
    viewKey: attachedView,
    isCancelled: () => false,
    fetchSnapshot: async etag => {
      seenEtags.push(etag);
      return {kind: 'ok', value: {messages: []}, etag: '"early-etag"'};
    },
    prepareHistory: async () => ({ok: true}),
    commitSnapshot: (snapshot, applyResult) => {
      persisted = snapshot.messages;
      if (applyResult.allowHydrate) {
        hydrated.add(attachedView);
      }
    },
  });
  assert.deepEqual(seenEtags, [undefined]);
  assert.equal(hydrated.has(attachedView), true);
  assert.equal(etags.get(attachedView), '"early-etag"');
  assert.deepEqual(persisted, []);

  // Second configured refresh after early hydration MUST NOT skip and receives persisted input!
  await executeTranscriptSnapshot({
    lifecycle,
    viewKey: attachedView,
    isCancelled: () => false,
    fetchSnapshot: async etag => {
      seenEtags.push(etag);
      return {kind: 'ok', value: {messages: [{id: 'user-o1'}]}, etag: '"with-input-etag"'};
    },
    prepareHistory: async () => ({ok: true}),
    commitSnapshot: snapshot => {
      persisted = snapshot.messages;
    },
  });
  assert.deepEqual(seenEtags, [undefined, '"early-etag"']);
  assert.deepEqual(persisted, [{id: 'user-o1'}]);

  // Since Step 17 a client-owned active run continues its configured snapshots too (its assistant and
  // pending inputs are protected presentations); the submit cleared the ETag, so the request is unconditional.
  const ownedEtags = [];
  let ownedPersisted;
  lifecycle.beginRunAttempt(ownedView, {kind: 'submit'});
  const owned = await executeTranscriptSnapshot({
    lifecycle,
    viewKey: ownedView,
    isCancelled: () => false,
    fetchSnapshot: async etag => {
      ownedEtags.push(etag);
      return {kind: 'ok', value: {messages: [{id: 'user-o2'}]}, etag: '"owned"'};
    },
    prepareHistory: async () => ({ok: true}),
    commitSnapshot: snapshot => {
      ownedPersisted = snapshot.messages;
    },
  });
  assert.equal(owned.applied, true);
  assert.deepEqual(ownedEtags, [undefined]);
  assert.deepEqual(ownedPersisted, [{id: 'user-o2'}]);
});

test('terminal barriers (all outcomes + finally non-overwrite) deliver coalesced unconditional refresh to background views even when list refresh fails', async () => {
  const focusedView = 'root:focused';
  const backgroundView = 'root:background';
  const retained = new Set([focusedView, backgroundView]);
  const etags = new Map([[backgroundView, '"bg-pre"']]);

  const requestedTranscripts = new Set();
  const fetchedSnapshots = [];
  let listErrorCount = 0;

  const lifecycle = createTranscriptLifecycle({
    etags,
    isViewRetained: key => retained.has(key),
    onRequestRefresh: viewKey => {
      requestedTranscripts.add(viewKey);
      transcriptRefresh.request();
    },
  });

  const transcriptRefresh = createCoalescedRefresh(async () => {
    const batch = [...requestedTranscripts];
    requestedTranscripts.clear();
    for (const viewKey of batch) {
      await executeTranscriptSnapshot({
        lifecycle,
        viewKey,
        isCancelled: () => false,
        fetchSnapshot: async etag => {
          fetchedSnapshots.push({viewKey, etag});
          return {kind: 'ok', value: {messages: [{id: `${viewKey}-post`}]}, etag: `"${viewKey}-post"`};
        },
        prepareHistory: async () => ({ok: true}),
        commitSnapshot: () => {},
      });
    }
  }, error => {
    throw error;
  });

  // Failing session list refresh must not prevent pending background transcript refresh.
  const sessionRefresh = createCoalescedRefresh(async () => {
    try {
      throw new Error('list endpoint 500');
    } finally {
      for (const pending of lifecycle.viewsNeedingUnconditionalSnapshot()) {
        requestedTranscripts.add(pending);
        transcriptRefresh.request();
      }
    }
  }, () => {
    listErrorCount += 1;
  });

  // Background view completes -> terminal barrier clears ETag, coalesced refresh runs unconditionally.
  const bgAttempt = lifecycle.beginRunAttempt(backgroundView, {kind: 'submit'});
  lifecycle.bindRunTurnId(backgroundView, bgAttempt.attemptId, 'turn-bg');
  const termCompleted = lifecycle.noteRunTerminal(backgroundView, bgAttempt.attemptId, {
    turnId: 'turn-bg',
    outcome: 'completed',
    retainPartialContent: false,
  });
  assert.equal(termCompleted.clearEtag, true);
  assert.equal(termCompleted.requestRefresh, true);
  assert.equal(etags.has(backgroundView), false);

  // Generic finally fallback must NOT overwrite specific 'completed' outcome, and coalesced triggers stay single-flight.
  assert.equal(lifecycle.hasTerminalForAttempt(backgroundView, bgAttempt.attemptId), true);
  const finallyIgnored = lifecycle.noteRunTerminal(backgroundView, bgAttempt.attemptId, {
    outcome: 'unknown',
    retainPartialContent: true,
  });
  assert.equal(finallyIgnored.applied, false);
  assert.equal(lifecycle.getViewState(backgroundView)?.lastTerminal?.outcome, 'completed');

  await flushMicrotasks();
  assert.deepEqual(fetchedSnapshots, [{viewKey: backgroundView, etag: undefined}]);
  assert.equal(lifecycle.getLastAppliedResult(backgroundView)?.canonicalHandoffEligible, true);
  assert.equal(lifecycle.getLastAppliedResult(backgroundView)?.retainLivePartial, false);

  // If a pending terminal/attach view missed direct refresh (e.g. effect teardown), a failing list refresh still delivers it.
  fetchedSnapshots.length = 0;
  const bgAttach = lifecycle.beginRunAttempt(backgroundView, {kind: 'attach', turnId: 'turn-bg-2'});
  assert.equal(bgAttach.clearEtag, true);
  requestedTranscripts.clear();
  sessionRefresh.request();
  await flushMicrotasks();
  assert.equal(listErrorCount, 1);
  assert.deepEqual(fetchedSnapshots, [{viewKey: backgroundView, etag: undefined}]);

  // Verify failed, aborted, disconnected, and unknown (with retainPartialContent: true) preserve retainLivePartial.
  for (const [outcome, retainPartialContent] of [
    ['failed', true],
    ['aborted', true],
    ['disconnected', true],
    ['unknown', true],
  ]) {
    const viewKey = `root:${outcome}`;
    retained.add(viewKey);
    const attempt = lifecycle.beginRunAttempt(viewKey, {kind: 'submit'});
    lifecycle.bindRunTurnId(viewKey, attempt.attemptId, `turn-${outcome}`);
    // Wrong turnId ignored.
    const wrongTurn = lifecycle.noteRunTerminal(viewKey, attempt.attemptId, {
      turnId: 'wrong-turn',
      outcome,
      retainPartialContent,
    });
    assert.equal(wrongTurn.ignored, true);

    const res = lifecycle.noteRunTerminal(viewKey, attempt.attemptId, {
      turnId: `turn-${outcome}`,
      outcome,
      retainPartialContent,
    });
    assert.equal(res.applied, true);
    assert.equal(res.retainLivePartial, true);
    await flushMicrotasks();
    const applied = lifecycle.getLastAppliedResult(viewKey);
    assert.equal(applied?.satisfiesTerminalBarrier, true);
    assert.equal(applied?.canonicalHandoffEligible, false);
    assert.equal(applied?.retainLivePartial, true);
  }

  sessionRefresh.dispose();
  transcriptRefresh.dispose();
});

test('supplementary source wiring (not behavioral): App.tsx consumes the lifecycle seams at its mutation sites', () => {
  const app = readFileSync(new URL('./App.tsx', import.meta.url), 'utf8');
  assert.match(app, /createTranscriptLifecycle\(/);
  assert.match(app, /executeTranscriptSnapshot\(/);
  assert.match(app, /lifecycle\.beginRunAttempt\(sessionId,\s*\{kind:\s*'submit'\}\)/);
  assert.match(app, /lifecycle\.beginRunAttempt\(sessionId,\s*\{kind:\s*'attach',\s*turnId\}\)/);
  assert.match(app, /lifecycle\.bindRunTurnId\(sessionId,\s*attemptId,\s*run\.turn_id\)/);
  assert.match(app, /lifecycle\.isAppliedSnapshotCurrent\(ticket\)/);
  assert.match(app, /lifecycle\.ensureIncarnation\(uiId\)/);
  assert.match(app, /lifecycle\.isIncarnationCurrent\(uiId,\s*incarnation\)/);
  assert.match(app, /lifecycle\.captureListGuard\(/);
  assert.match(app, /lifecycle\.canApplyListMessages\(/);
  assert.match(app, /lifecycle\.viewsNeedingUnconditionalSnapshot\(\)/);
  assert.match(app, /transcriptLifecycleRef\.current\?\.disposeViews\(viewKeys\)/);
  assert.match(app, /requestTranscriptRefreshRef\.current\s*=\s*requestViewTranscriptRefresh/);
  // Step 15 rework seams: destructive operations, run cleanup, detach, quiet-stream backstop, drain.
  assert.equal((app.match(/await runOwnedViewOperation\(/g) ?? []).length, 3);
  assert.equal((app.match(/const owner = currentViewOperationOwner\(lifecycle, operation\);/g) ?? []).length, 3);
  assert.doesNotMatch(app, /operation\.owned|operation\.owner/);
  assert.equal((app.match(/settleRunCleanup\(lifecycle,/g) ?? []).length, 2);
  assert.match(app, /noteDetachedRunTerminal\(/);
  assert.match(app, /planQuietStreamTerminals\(activeRunTurnRefs\.current\.entries\(\)/);
  assert.match(app, /drainRequestedTranscripts\(\s*requestedTranscripts,/);
});

// ---------------------------------------------------------------------------
// Step 15 rework: destructive-operation ownership, run cleanup, drain isolation
// and quiet-stream terminal dispatch through the seams App consumes.
// ---------------------------------------------------------------------------

function okSnapshot(lifecycle, viewKey, etag, onCommit) {
  return executeTranscriptSnapshot({
    lifecycle,
    viewKey,
    isCancelled: () => false,
    fetchSnapshot: async () => ({kind: 'ok', value: {messages: [{id: etag}]}, etag}),
    prepareHistory: async () => ({ok: true}),
    commitSnapshot: (...args) => onCommit?.(...args),
  });
}

// The three destructive operations exactly as App configures them.
const DESTRUCTIVE_OPERATIONS = [
  {name: 'reset', invalidateOnEntry: true, invalidateOn: () => true, value: {}},
  {name: 'front-compaction', invalidateOnEntry: true, invalidateOn: () => true, value: {delete_mode: 'hard'}},
  {
    name: 'compaction',
    invalidateOnEntry: false,
    invalidateOn: outcome => outcome.ok && outcome.value.compacted,
    value: {compacted: true, retained_items: 1, compacted_items: 3},
  },
];

test('destructive operations superseded by disposal, same-key reopen or a newer attach never touch the replacement view (success and rejection)', async () => {
  for (const op of DESTRUCTIVE_OPERATIONS) {
    for (const settle of ['resolve', 'reject']) {
      for (const interference of ['dispose', 'reopen', 'attach']) {
        const label = `${op.name}/${settle}/${interference}`;
        const view = 'root:s1';
        const retained = new Set([view]);
        const etags = new Map([[view, '"before"']]);
        const refreshed = [];
        const lifecycle = createTranscriptLifecycle({
          etags,
          isViewRetained: key => retained.has(key),
          onRequestRefresh: key => refreshed.push(key),
        });
        await okSnapshot(lifecycle, view, '"hydrated"');
        const perform = deferred();
        const pending = runOwnedViewOperation({
          lifecycle,
          viewKey: view,
          invalidateOnEntry: op.invalidateOnEntry,
          perform: () => perform.promise,
          invalidateOn: op.invalidateOn,
        });

        let attempt;
        if (interference === 'dispose' || interference === 'reopen') {
          retained.delete(view);
          lifecycle.disposeViews([view]);
        }
        if (interference === 'reopen') {
          retained.add(view);
          assert.equal((await okSnapshot(lifecycle, view, '"replacement"')).applied, true, label);
        }
        if (interference === 'attach') {
          attempt = lifecycle.beginRunAttempt(view, {kind: 'attach', turnId: 't-new'});
          assert.equal((await okSnapshot(lifecycle, view, '"replacement"')).applied, true, label);
        }
        const before = lifecycle.getViewState(view);
        const lastApplied = lifecycle.getLastAppliedResult(view);

        if (settle === 'resolve') {
          perform.resolve(op.value);
        } else {
          perform.reject(new Error('server said no'));
        }
        const result = await pending;
        assert.equal(result.owned, false, label);
        assert.equal(result.ok, settle === 'resolve', label);
        assert.equal('owner' in result, false, label);

        // No lifecycle resurrection, invalidation, ETag or applied-result change.
        assert.equal(lifecycle.getViewState(view), before, label);
        assert.equal(lifecycle.getLastAppliedResult(view), lastApplied, label);
        assert.deepEqual(refreshed, [], label);
        if (interference === 'dispose') {
          assert.equal(before, undefined, label);
          assert.equal(etags.has(view), false, label);
        } else {
          assert.equal(etags.get(view), '"replacement"', label);
          assert.equal(lifecycle.needsUnconditional(view), false, label);
        }
        if (interference === 'attach') {
          assert.equal(lifecycle.isAttemptCurrent(view, attempt.attemptId), true, label);
        }
      }
    }
  }
});

test('current destructive operations drop pre- and mid-operation snapshots, then a fresh snapshot applies; queued updaters re-check the final owner', async () => {
  for (const op of DESTRUCTIVE_OPERATIONS) {
    for (const settle of ['resolve', 'reject']) {
      const label = `${op.name}/${settle}`;
      const view = 'root:s1';
      const retained = new Set([view]);
      const etags = new Map([[view, '"before"']]);
      const lifecycle = createTranscriptLifecycle({etags, isViewRetained: key => retained.has(key)});
      const commits = [];
      const startDeferredSnapshot = () => {
        const fetch = deferred();
        const promise = executeTranscriptSnapshot({
          lifecycle,
          viewKey: view,
          isCancelled: () => false,
          fetchSnapshot: async () => fetch.promise,
          prepareHistory: async () => ({ok: true}),
          commitSnapshot: snapshot => commits.push(snapshot.messages[0].id),
        });
        return {fetch, promise};
      };

      const preOperation = startDeferredSnapshot();
      const perform = deferred();
      const pending = runOwnedViewOperation({
        lifecycle,
        viewKey: view,
        invalidateOnEntry: op.invalidateOnEntry,
        perform: () => perform.promise,
        invalidateOn: op.invalidateOn,
      });
      const midOperation = startDeferredSnapshot();
      if (settle === 'resolve') {
        perform.resolve(op.value);
      } else {
        perform.reject(new Error('server said no'));
      }
      const result = await pending;
      assert.equal(result.owned, true, label);
      assert.equal(result.ok, settle === 'resolve', label);
      const invalidated = settle === 'resolve' || op.invalidateOnEntry;

      preOperation.fetch.resolve({kind: 'ok', value: {messages: [{id: 'pre'}]}, etag: '"pre"'});
      midOperation.fetch.resolve({kind: 'ok', value: {messages: [{id: 'mid'}]}, etag: '"mid"'});
      const [preResult, midResult] = [await preOperation.promise, await midOperation.promise];
      if (invalidated) {
        assert.equal(preResult.applied, false, label);
        assert.equal(midResult.applied, false, label);
        assert.deepEqual(commits, [], label);
        assert.equal(etags.has(view), false, label);
      }

      const fresh = await okSnapshot(lifecycle, view, '"fresh"');
      assert.equal(fresh.applied, true, label);
      assert.equal(etags.get(view), '"fresh"', label);

      // A React updater queued by the completion re-checks the final owner purely.
      const owner = result.owner;
      const queued = () => lifecycle.isViewOperationCurrent(owner);
      assert.equal(queued(), true, label);
      lifecycle.beginRunAttempt(view, {kind: 'submit'});
      assert.equal(queued(), false, label);
    }
  }

  // Compaction that compacted nothing keeps the view's incarnation and snapshots.
  const view = 'root:s2';
  const lifecycle = createTranscriptLifecycle({isViewRetained: key => key === view});
  const before = lifecycle.getViewState(view);
  const result = await runOwnedViewOperation({
    lifecycle,
    viewKey: view,
    invalidateOnEntry: false,
    perform: async () => ({compacted: false, retained_items: 2}),
    invalidateOn: DESTRUCTIVE_OPERATIONS[2].invalidateOn,
  });
  assert.equal(result.owned, true);
  assert.equal(before, undefined);
  assert.equal(result.owner.incarnation, lifecycle.getViewState(view).incarnation);
  assert.equal(lifecycle.completeViewOperation({viewKey: view, incarnation: 0}), undefined);
});

/**
 * App's await continuation for one destructive operation, reduced to its view
 * effects: it resumes, asks `currentViewOperationOwner` (the seam App calls at
 * all three sites) and only then touches epoch, ETag, hydration and refresh.
 * Notifications are global and are recorded either way.
 */
function consumeLikeApp(lifecycle, op, operation, app) {
  const viewKey = 'root:s1';
  if (op.name === 'compaction' && !operation.ok) {
    app.notifications.push('compaction-failed');
    return undefined;
  }
  const owner = currentViewOperationOwner(lifecycle, operation);
  if (owner === undefined) {
    app.notifications.push(`${op.name}-superseded-${operation.ok ? 'ok' : 'error'}`);
    return undefined;
  }
  const isOwned = () => lifecycle.isViewOperationCurrent(owner);
  if (op.name === 'compaction') {
    if (operation.value.compacted) {
      app.epochs.set(viewKey, (app.epochs.get(viewKey) ?? 0) + 1);
      app.hydrated.delete(viewKey);
      app.refreshes.push(viewKey);
    }
    app.queued.push(isOwned);
    app.notifications.push('compaction-ok');
    return owner;
  }
  if (op.name === 'reset') {
    app.epochs.set(viewKey, (app.epochs.get(viewKey) ?? 0) + 1);
  }
  app.etags.delete(viewKey);
  if (operation.ok) {
    app.hydrated.delete(viewKey);
  }
  app.queued.push(isOwned);
  app.notifications.push(`${op.name}-${operation.ok ? 'ok' : 'error'}`);
  app.refreshes.push(viewKey);
  return owner;
}

test('a destructive result still owned at helper settlement is rejected when the view is replaced before App\'s continuation resumes; a still-current result keeps its effects', async () => {
  for (const op of DESTRUCTIVE_OPERATIONS) {
    for (const settle of ['resolve', 'reject']) {
      for (const interference of ['none', 'dispose', 'reopen', 'attach']) {
        const label = `${op.name}/${settle}/${interference}`;
        const view = 'root:s1';
        const retained = new Set([view]);
        const etags = new Map([[view, '"before"']]);
        const lifecycleRefreshes = [];
        const lifecycle = createTranscriptLifecycle({
          etags,
          isViewRetained: key => retained.has(key),
          onRequestRefresh: key => lifecycleRefreshes.push(key),
        });
        await okSnapshot(lifecycle, view, '"hydrated"');
        const app = {
          etags,
          epochs: new Map([[view, 7]]),
          hydrated: new Set([view]),
          refreshes: [],
          notifications: [],
          queued: [],
        };
        const perform = deferred();
        const pending = runOwnedViewOperation({
          lifecycle,
          viewKey: view,
          invalidateOnEntry: op.invalidateOnEntry,
          perform: () => perform.promise,
          invalidateOn: op.invalidateOn,
        });

        // Registered before App's continuation on the same settled promise, so it
        // runs after the helper's own ownership check and conditional completion
        // but before App resumes: the nested promise boundary, no timer.
        let attempt;
        let interfered;
        const replace = pending.then(async settled => {
          if (interference === 'dispose' || interference === 'reopen') {
            retained.delete(view);
            lifecycle.disposeViews([view]);
            app.hydrated.delete(view);
          }
          if (interference === 'reopen') {
            retained.add(view);
            lifecycle.ensureIncarnation(view);
            etags.set(view, '"replacement"');
            app.hydrated.add(view);
          }
          if (interference === 'attach') {
            attempt = lifecycle.beginRunAttempt(view, {kind: 'attach', turnId: 't-new'});
            etags.set(view, '"replacement"');
          }
          interfered = {
            settled,
            state: lifecycle.getViewState(view),
            lastApplied: lifecycle.getLastAppliedResult(view),
          };
        });
        const consumed = pending.then(operation => consumeLikeApp(lifecycle, op, operation, app));

        if (settle === 'resolve') {
          perform.resolve(op.value);
        } else {
          perform.reject(new Error('server said no'));
        }
        const owner = await consumed;
        await replace;

        const compactionFailure = op.name === 'compaction' && settle === 'reject';
        // The helper settled while it still owned the view.
        assert.equal(interfered.settled.owned, true, label);
        if (interference === 'none') {
          if (compactionFailure) {
            assert.equal(owner, undefined, label);
            assert.deepEqual(app.notifications, ['compaction-failed'], label);
            assert.deepEqual(app.refreshes, [], label);
            continue;
          }
          assert.deepEqual(owner, interfered.settled.owner, label);
          assert.equal(lifecycle.isViewOperationCurrent(owner), true, label);
          assert.equal(app.queued.every(isOwned => isOwned()), true, label);
          assert.deepEqual(app.refreshes, [view], label);
          assert.equal(app.hydrated.has(view), settle === 'reject', label);
          assert.equal(app.epochs.get(view), op.name === 'front-compaction' ? 7 : 8, label);
          assert.equal(etags.has(view), false, label);
          assert.equal(app.notifications.length, 1, label);
          continue;
        }

        // ... yet its final owner is no longer current when App resumes.
        assert.equal(lifecycle.isViewOperationCurrent(interfered.settled.owner), false, label);
        assert.equal(owner, undefined, label);
        assert.deepEqual(
          app.notifications,
          [compactionFailure ? 'compaction-failed' : `${op.name}-superseded-${settle === 'resolve' ? 'ok' : 'error'}`],
          label,
        );
        // The replacement keeps its incarnation/attempt, ETag, applied snapshot,
        // epoch, hydration and refresh state.
        assert.equal(lifecycle.getViewState(view), interfered.state, label);
        assert.equal(lifecycle.getLastAppliedResult(view), interfered.lastApplied, label);
        assert.equal(app.epochs.get(view), 7, label);
        assert.deepEqual(app.refreshes, [], label);
        assert.deepEqual(app.queued, [], label);
        assert.deepEqual(lifecycleRefreshes, [], label);
        if (interference === 'dispose') {
          assert.equal(interfered.state, undefined, label);
          assert.equal(app.hydrated.has(view), false, label);
        } else {
          assert.equal(etags.get(view), '"replacement"', label);
          assert.equal(app.hydrated.has(view), true, label);
        }
        if (interference === 'attach') {
          assert.equal(lifecycle.isAttemptCurrent(view, attempt.attemptId), true, label);
        }
      }
    }
  }
});

test('run cleanup releases an invalidated attempt\'s controller only, and finalizes just the current attempt without overwriting its specific terminal', () => {
  const view = 'root:s1';
  const retained = new Set([view]);
  const refreshed = [];
  const lifecycle = createTranscriptLifecycle({
    isViewRetained: key => retained.has(key),
    onRequestRefresh: key => refreshed.push(key),
  });

  // Another controller holds the slot: the settling stream does nothing.
  const stale = lifecycle.beginRunAttempt(view, {kind: 'submit'});
  assert.deepEqual(
    settleRunCleanup(lifecycle, {viewKey: view, attemptId: stale.attemptId, controllerOwned: false, aborted: false}),
    {releaseController: false, finalizeView: false},
  );
  assert.equal(lifecycle.hasTerminalForAttempt(view, stale.attemptId), false);

  // Disposed (and disposed-then-reopened) view: only the obsolete controller is released.
  retained.delete(view);
  lifecycle.disposeViews([view]);
  assert.deepEqual(
    settleRunCleanup(lifecycle, {viewKey: view, attemptId: stale.attemptId, controllerOwned: true, aborted: false}),
    {releaseController: true, finalizeView: false},
  );
  assert.equal(lifecycle.getViewState(view), undefined);
  retained.add(view);
  const reopened = lifecycle.ensureIncarnation(view);
  assert.deepEqual(
    settleRunCleanup(lifecycle, {viewKey: view, attemptId: stale.attemptId, controllerOwned: true, aborted: true}),
    {releaseController: true, finalizeView: false},
  );
  assert.equal(lifecycle.getViewState(view).incarnation, reopened);
  assert.equal(lifecycle.getViewState(view).lastTerminal, undefined);
  assert.deepEqual(refreshed, []);

  // Current attempt without a specific terminal: generic fallback + refresh.
  const current = lifecycle.beginRunAttempt(view, {kind: 'submit'});
  assert.deepEqual(
    settleRunCleanup(lifecycle, {viewKey: view, attemptId: current.attemptId, controllerOwned: true, aborted: true}),
    {releaseController: true, finalizeView: true},
  );
  assert.equal(lifecycle.getViewState(view).lastTerminal.outcome, 'aborted');
  assert.deepEqual(refreshed, [view]);

  // Specific terminal recorded first is never overwritten by the generic finally.
  const next = lifecycle.beginRunAttempt(view, {kind: 'submit'});
  lifecycle.noteRunTerminal(view, next.attemptId, {outcome: 'completed', retainPartialContent: false});
  settleRunCleanup(lifecycle, {viewKey: view, attemptId: next.attemptId, controllerOwned: true, aborted: false});
  assert.equal(lifecycle.getViewState(view).lastTerminal.outcome, 'completed');
});

test('one view\'s failing snapshot or history does not starve a retained background view queued in the same drain; the failed view recovers later and teardown stops queued work', async () => {
  for (const failure of ['fetch', 'history']) {
    const focused = 'root:focused';
    const background = 'root:bg';
    const blocker = 'root:blocker';
    const retained = new Set([focused, background, blocker]);
    const etags = new Map([[background, '"bg-pre"'], [focused, '"f-pre"']]);
    const requested = new Map();
    const fetched = [];
    const errors = [];
    let drainRun = 0;
    let cancelled = false;
    let focusedFails = true;
    const blockerFetch = deferred();
    const lifecycle = createTranscriptLifecycle({
      etags,
      isViewRetained: key => retained.has(key),
      onRequestRefresh: key => request(key),
    });
    const load = viewKey =>
      executeTranscriptSnapshot({
        lifecycle,
        viewKey,
        isCancelled: () => cancelled,
        fetchSnapshot: async etag => {
          fetched.push({viewKey, etag, drainRun});
          if (viewKey === blocker) {
            return blockerFetch.promise;
          }
          if (viewKey === focused && focusedFails && failure === 'fetch') {
            throw new Error('snapshot 500');
          }
          return {kind: 'ok', value: {messages: []}, etag: `"${viewKey}-post"`};
        },
        prepareHistory: async () => {
          if (viewKey === focused && focusedFails && failure === 'history') {
            throw new Error('history 500');
          }
          return {ok: true};
        },
        commitSnapshot: () => {},
      });
    const refresh = createCoalescedRefresh(
      () => {
        drainRun += 1;
        return drainRequestedTranscripts(requested, load, {
          isCancelled: () => cancelled,
          onError: (error, viewKey) => errors.push({viewKey, message: error.message}),
        });
      },
      error => errors.push({viewKey: '*', message: error.message}),
    );
    function request(viewKey) {
      requested.set(viewKey, viewKey);
      refresh.request();
    }

    // A drain is in flight, so the focused view and the background terminal
    // view queue into the same later batch, focused first (as App enqueues).
    request(blocker);
    const bgAttempt = lifecycle.beginRunAttempt(background, {kind: 'submit'});
    lifecycle.bindRunTurnId(background, bgAttempt.attemptId, 't-bg');
    request(focused);
    lifecycle.noteRunTerminal(background, bgAttempt.attemptId, {turnId: 't-bg', outcome: 'completed'});
    // A failing /sessions refresh still enqueues the pending views in its finally.
    try {
      throw new Error('list 500');
    } catch {
      // list failure is reported elsewhere
    } finally {
      for (const pending of lifecycle.viewsNeedingUnconditionalSnapshot()) {
        request(pending);
      }
    }
    blockerFetch.resolve({kind: 'ok', value: {messages: []}, etag: '"blocker"'});
    for (let i = 0; i < 10; i += 1) await flushMicrotasks();

    const focusedFetch = fetched.find(entry => entry.viewKey === focused);
    const backgroundFetch = fetched.find(entry => entry.viewKey === background);
    assert.equal(focusedFetch.drainRun, 2, failure);
    assert.deepEqual(backgroundFetch, {viewKey: background, etag: undefined, drainRun: 2}, failure);
    assert.equal(lifecycle.needsUnconditional(background), false, failure);
    assert.equal(lifecycle.getLastAppliedResult(background)?.satisfiesTerminalBarrier, true, failure);
    assert.equal(etags.get(background), '"root:bg-post"', failure);
    assert.deepEqual(errors, [{viewKey: focused, message: failure === 'fetch' ? 'snapshot 500' : 'history 500'}], failure);
    assert.equal(lifecycle.getLastAppliedResult(focused), undefined, failure);
    assert.equal(etags.get(focused), '"f-pre"', failure);
    assert.equal(drainRun, 2, failure);

    // The failed view is not retried by itself; a later ordinary refresh recovers it.
    focusedFails = false;
    request(focused);
    for (let i = 0; i < 5; i += 1) await flushMicrotasks();
    assert.equal(drainRun, 3, failure);
    assert.equal(lifecycle.getLastAppliedResult(focused)?.allowApply, true, failure);
    assert.equal(etags.get(focused), '"root:focused-post"', failure);

    // Teardown: queued obsolete work cannot apply after cancellation/disposal.
    fetched.length = 0;
    const blockedAgain = deferred();
    blockerFetch.promise = blockedAgain.promise;
    request(blocker);
    request(background);
    cancelled = true;
    retained.delete(background);
    lifecycle.disposeViews([background]);
    blockedAgain.resolve({kind: 'ok', value: {messages: []}, etag: '"late"'});
    for (let i = 0; i < 5; i += 1) await flushMicrotasks();
    assert.deepEqual(fetched.map(entry => entry.viewKey), [blocker], failure);
    assert.equal(lifecycle.getViewState(background), undefined, failure);
    assert.equal(etags.get(blocker), '"blocker"', failure);
    refresh.dispose();
  }
});

test('quiet-stream poll dispatch ends only the matching turn of a non-focused profile view, refreshes it unconditionally, and ignores wrong-turn and older-attempt observations', async () => {
  const focused = 'root:s1';
  const profileView = 'root:s1\u0000fast';
  const newer = 'root:s2';
  const retained = new Set([focused, profileView, newer]);
  const etags = new Map([[profileView, '"profile-pre"'], [focused, '"focused-pre"']]);
  const requested = new Map();
  const fetched = [];
  const lifecycle = createTranscriptLifecycle({
    etags,
    isViewRetained: key => retained.has(key),
    onRequestRefresh: key => {
      requested.set(key, key);
      refresh.request();
    },
  });
  const refresh = createCoalescedRefresh(
    () => drainRequestedTranscripts(requested, viewKey =>
      executeTranscriptSnapshot({
        lifecycle,
        viewKey,
        isCancelled: () => false,
        fetchSnapshot: async etag => {
          fetched.push({viewKey, etag});
          return {kind: 'ok', value: {messages: []}, etag: `"${viewKey}-post"`};
        },
        prepareHistory: async () => ({ok: true}),
        commitSnapshot: () => {},
      }), {isCancelled: () => false, onError: () => {}}),
    () => {},
  );

  const activeTurns = new Map();
  const controllers = new Map();
  const start = (viewKey, turnId) => {
    const attempt = lifecycle.beginRunAttempt(viewKey, {kind: 'submit'});
    lifecycle.bindRunTurnId(viewKey, attempt.attemptId, turnId);
    activeTurns.set(viewKey, turnId);
    const controller = {};
    controllers.set(viewKey, controller);
    return {attempt, controller};
  };
  const focusedRun = start(focused, 't-focused');
  const profileRun = start(profileView, 't-profile');
  // A newer submit on s2 whose turn is not bound yet; the stale record names the old turn.
  activeTurns.set(newer, 't-old');
  const newerAttempt = lifecycle.beginRunAttempt(newer, {kind: 'submit'});
  // The profile view's SSE stays silent: its promise never settles during the poll.
  const quietStream = deferred();
  let quietSettled = false;
  void quietStream.promise.then(() => {
    quietSettled = true;
  });
  // Seed etags again after submit cleared them, to prove the barrier clears them.
  etags.set(profileView, '"profile-mid"');

  const server = {
    [focused]: {turn_id: 't-previous', status: 'completed', started_at: 'x'},
    [profileView]: {turn_id: 't-profile', status: 'completed', started_at: 'x'},
    [newer]: {turn_id: 't-old', status: 'completed', started_at: 'x'},
  };
  const ended = planQuietStreamTerminals(activeTurns.entries(), viewKey => server[viewKey]);
  assert.deepEqual(ended, [
    {viewKey: profileView, turnId: 't-profile', outcome: 'completed', retainPartialContent: false, serverEnded: true},
    {viewKey: newer, turnId: 't-old', outcome: 'completed', retainPartialContent: false, serverEnded: true},
  ]);
  const detached = [];
  for (const terminal of ended) {
    // App's detachRun: lifecycle half first, then the controller slot.
    if (noteDetachedRunTerminal(lifecycle, activeTurns, terminal.viewKey, terminal)) {
      controllers.delete(terminal.viewKey);
      activeTurns.delete(terminal.viewKey);
      detached.push(terminal.viewKey);
    }
  }
  assert.deepEqual(detached, [profileView]);
  for (let i = 0; i < 5; i += 1) await flushMicrotasks();
  assert.equal(quietSettled, false);
  assert.deepEqual(fetched, [{viewKey: profileView, etag: undefined}]);
  assert.equal(lifecycle.getLastAppliedResult(profileView)?.canonicalHandoffEligible, true);
  // Wrong turn (focused) and older-attempt (newer) observations changed nothing.
  assert.equal(lifecycle.isAttemptCurrent(focused, focusedRun.attempt.attemptId), true);
  assert.equal(lifecycle.getViewState(focused).lastTerminal, undefined);
  assert.equal(lifecycle.isAttemptCurrent(newer, newerAttempt.attemptId), true);
  assert.equal(lifecycle.getViewState(newer).lastTerminal, undefined);
  assert.equal(controllers.has(newer), false);
  assert.equal(activeTurns.get(newer), 't-old');

  // The silent stream finally settles: its controller slot is gone, so nothing happens,
  // and the specific completed terminal is never overwritten.
  quietStream.resolve();
  await flushMicrotasks();
  assert.deepEqual(
    settleRunCleanup(lifecycle, {
      viewKey: profileView,
      attemptId: profileRun.attempt.attemptId,
      controllerOwned: controllers.get(profileView) === profileRun.controller,
      aborted: true,
    }),
    {releaseController: false, finalizeView: false},
  );
  assert.equal(lifecycle.getViewState(profileView).lastTerminal.outcome, 'completed');

  // Outcome and partial-retention classification for each server status.
  const statuses = new Map([['a', 'failed'], ['b', 'aborted'], ['c', 'completed'], ['d', 'running'], ['e', 'mystery']]);
  const plans = planQuietStreamTerminals(
    [...statuses.keys()].map(key => [key, `t-${key}`]),
    key => ({turn_id: `t-${key}`, status: statuses.get(key), started_at: 'x'}),
  );
  assert.deepEqual(plans.map(plan => [plan.viewKey, plan.outcome, plan.retainPartialContent, plan.serverEnded]), [
    // A server-failed turn is a completed turn: its partial does not outlive the post-terminal snapshot.
    ['a', 'failed', false, true],
    ['b', 'aborted', true, true],
    ['c', 'completed', false, true],
    // A non-running status the client does not recognize ends the local run but is no server-end evidence.
    ['e', 'unknown', true, false],
  ]);
  assert.deepEqual(planQuietStreamTerminals([['x', 't-x']], () => undefined), []);
  refresh.dispose();
});

test('terminal presentation op: emitted once, when an attempt terminal is first recorded and before its refresh request; repeats, upgrades, stale attempts and missing views emit nothing', () => {
  const view = 'root:s1';
  const events = [];
  const lifecycle = createTranscriptLifecycle({
    isViewRetained: key => key === view,
    onRequestRefresh: key => events.push(`refresh:${key}`),
    onPendingInputs: op => events.push(op.kind === 'terminal' ? `terminal:${op.viewKey}:${op.attemptId}` : op.kind),
  });
  assert.equal(lifecycle.noteRunTerminal(view, 1, {outcome: 'completed', retainPartialContent: false}).applied, false);
  const first = lifecycle.beginRunAttempt(view, {kind: 'submit'}).attemptId;
  lifecycle.bindRunTurnId(view, first, 'turn-1');
  events.length = 0;
  lifecycle.noteRunTerminal(view, first, {outcome: 'completed', retainPartialContent: false});
  assert.deepEqual(events, [`terminal:${view}:${first}`, `refresh:${view}`]);
  events.length = 0;
  lifecycle.noteRunTerminal(view, first, {outcome: 'aborted', retainPartialContent: true});
  lifecycle.noteRunTerminal(view, first, {outcome: 'completed', retainPartialContent: false, serverEnded: true});
  lifecycle.confirmRunServerEnd(view, 'turn-1');
  assert.equal(events.some(event => event.startsWith('terminal:')), false);
  const second = lifecycle.beginRunAttempt(view, {kind: 'submit'}).attemptId;
  events.length = 0;
  lifecycle.noteRunTerminal(view, first, {outcome: 'completed', retainPartialContent: false});
  assert.deepEqual(events, []);
  assert.equal(noteDetachedRunTerminal(lifecycle, new Map(), view, {outcome: 'unknown'}), true);
  assert.deepEqual(events.filter(event => event.startsWith('terminal:')), [`terminal:${view}:${second}`]);
});
