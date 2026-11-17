import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';

import {createCoalescedRefresh} from './coalesced-refresh.ts';
import {shouldSkipTranscriptLoad} from './transcript-load-policy.ts';
import {
  createTranscriptLifecycle,
  executeTranscriptSnapshot,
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
      shouldSkip: options.shouldSkip ?? (() => false),
      lookUpHistory: options.lookUpHistory ?? (async () => {}),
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
    shouldSkip: () => false,
    lookUpHistory: async () => {},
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
    shouldSkip: () => false,
    lookUpHistory: async () => {},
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
    shouldSkip: () => false,
    lookUpHistory: async () => {},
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

test('attach clears pre-input ETag, allows continued snapshots after early hydration, and keeps client-owned active run skipped', async () => {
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
    shouldSkip: () =>
      shouldSkipTranscriptLoad({
        sessionId: attachedView,
        activeRunSessionId: attachedView,
        attachedRunSessionId: attachedView,
        transcriptHydrated: hydrated.has(attachedView),
      }),
    lookUpHistory: async () => {},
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
    shouldSkip: () =>
      shouldSkipTranscriptLoad({
        sessionId: attachedView,
        activeRunSessionId: attachedView,
        attachedRunSessionId: attachedView,
        transcriptHydrated: hydrated.has(attachedView),
      }),
    lookUpHistory: async () => {},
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

  // Client-owned active run remains protected by skip in Step 15.
  let ownedFetched = false;
  let ownedHistoryLookedUp = false;
  lifecycle.beginRunAttempt(ownedView, {kind: 'submit'});
  await executeTranscriptSnapshot({
    lifecycle,
    viewKey: ownedView,
    isCancelled: () => false,
    shouldSkip: () =>
      shouldSkipTranscriptLoad({
        sessionId: ownedView,
        activeRunSessionId: ownedView,
        attachedRunSessionId: null,
        transcriptHydrated: false,
      }),
    lookUpHistory: async () => {
      ownedHistoryLookedUp = true;
    },
    fetchSnapshot: async () => {
      ownedFetched = true;
      return {kind: 'ok', value: {messages: []}, etag: '"never"'};
    },
    prepareHistory: async () => ({ok: true}),
    commitSnapshot: () => {},
  });
  assert.equal(ownedFetched, false);
  assert.equal(ownedHistoryLookedUp, true);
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
        shouldSkip: () => false,
        lookUpHistory: async () => {},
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

test('App.tsx wires transcriptLifecycleRef, executeTranscriptSnapshot, guards, and refresh routing at real mutation seams', () => {
  const app = readFileSync(new URL('./App.tsx', import.meta.url), 'utf8');
  assert.match(app, /createTranscriptLifecycle\(/);
  assert.match(app, /executeTranscriptSnapshot\(/);
  assert.match(app, /lifecycle\.beginRunAttempt\(sessionId,\s*\{kind:\s*'submit'\}\)/);
  assert.match(app, /lifecycle\.beginRunAttempt\(sessionId,\s*\{kind:\s*'attach',\s*turnId\}\)/);
  assert.match(app, /lifecycle\.bindRunTurnId\(sessionId,\s*attemptId,\s*run\.turn_id\)/);
  assert.match(app, /lifecycle\.hasTerminalForAttempt\(sessionId,\s*attemptId\)/);
  assert.match(app, /lifecycle\.isAppliedSnapshotCurrent\(ticket\)/);
  assert.match(app, /lifecycle\.ensureIncarnation\(uiId\)/);
  assert.match(app, /lifecycle\.isIncarnationCurrent\(uiId,\s*incarnation\)/);
  assert.match(app, /lifecycle\.captureListGuard\(/);
  assert.match(app, /lifecycle\.canApplyListMessages\(/);
  assert.match(app, /lifecycle\.viewsNeedingUnconditionalSnapshot\(\)/);
  assert.match(app, /transcriptLifecycleRef\.current\?\.disposeViews\(viewKeys\)/);
  assert.match(app, /requestTranscriptRefreshRef\.current\s*=\s*requestViewTranscriptRefresh/);
});
