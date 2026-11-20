import assert from 'node:assert/strict';
import test from 'node:test';

import {
  EMPTY_TRANSCRIPT_SNAPSHOT_STATE,
  applySnapshotSuccess,
  beginRunAttempt,
  beginSnapshotRequest,
  bindRunTurnId,
  completeSnapshotNonSuccess,
  confirmRunServerEnd,
  disposeView,
  isSnapshotTicketCurrent,
  needsUnconditionalSnapshot,
  noteAcceptedInput,
  noteRunTerminal,
  noteSteerEvent,
  noteSteerStateEvent,
  resetView,
} from './transcript-snapshot-state.ts';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return {promise, resolve, reject};
}

test('deferred fetch and history awaits reject stale applies across submit, attach, accept, reset, and terminal', async () => {
  const viewA = 'root:s1';
  let state = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;

  // Simulate async snapshot pipeline using deferred fetch + history promises.
  const runAsyncSnapshot = async (fetchDeferred, historyDeferred) => {
    const started = beginSnapshotRequest(state, viewA);
    state = started.state;
    const ticket = started.ticket;

    const fetchResult = await fetchDeferred.promise;
    const afterFetchCheck = isSnapshotTicketCurrent(state, ticket);
    if (!afterFetchCheck.current || fetchResult.kind !== 'ok') {
      const nonOk = completeSnapshotNonSuccess(
        state,
        ticket,
        fetchResult.kind === 'not_modified' ? 'not_modified' : 'error',
      );
      state = nonOk.state;
      return {stage: 'fetch', check: afterFetchCheck, result: nonOk};
    }

    await historyDeferred.promise;
    const afterHistoryCheck = isSnapshotTicketCurrent(state, ticket);
    const applied = applySnapshotSuccess(state, ticket);
    state = applied.state;
    return {stage: 'history', check: afterHistoryCheck, result: applied};
  };

  // 1. Pre-submit snapshot invalidated during fetch by submit.
  const f1 = deferred();
  const h1 = deferred();
  const p1 = runAsyncSnapshot(f1, h1);
  const sub = beginRunAttempt(state, viewA, {kind: 'submit'});
  state = sub.state;
  f1.resolve({kind: 'ok'});
  h1.resolve();
  const r1 = await p1;
  assert.equal(r1.check.current, false);
  assert.equal(r1.check.reason, 'incarnation_mismatch');
  assert.equal(r1.result.allowApply, false);
  assert.equal(r1.result.allowRememberEtag, false);
  assert.equal(r1.result.allowHydrate, false);

  // 2. Post-submit snapshot passes fetch, then input marker arrives BEFORE history resolves.
  state = bindRunTurnId(state, viewA, sub.attemptId, 'turn-1').state;
  const f2 = deferred();
  const h2 = deferred();
  const p2 = runAsyncSnapshot(f2, h2);
  f2.resolve({kind: 'ok'});
  // Let microtask after f2 complete so p2 is now waiting on h2.
  await Promise.resolve();
  const acc = noteAcceptedInput(state, viewA, sub.attemptId, {
    turn_id: 'turn-1',
    has_message: true,
    message_id: 'session-user-o1',
  });
  state = acc.state;
  assert.equal(acc.clearEtag, true);
  assert.equal(acc.requestRefresh, true);
  assert.equal(needsUnconditionalSnapshot(state, viewA), true);

  h2.resolve();
  const r2 = await p2;
  assert.equal(r2.stage, 'history');
  assert.equal(r2.check.current, false);
  assert.equal(r2.check.reason, 'generation_stale');
  assert.equal(r2.result.allowApply, false);
  assert.equal(r2.result.acknowledgedFrontier, 0);
  assert.equal(needsUnconditionalSnapshot(state, viewA), true);

  // 3. Fresh post-marker snapshot succeeds and acknowledges captured frontier only.
  const f3 = deferred();
  const h3 = deferred();
  const p3 = runAsyncSnapshot(f3, h3);
  f3.resolve({kind: 'ok'});
  h3.resolve();
  const r3 = await p3;
  assert.equal(r3.result.allowApply, true);
  assert.equal(r3.result.allowRememberEtag, true);
  assert.equal(r3.result.allowHydrate, true);
  assert.equal(r3.result.acknowledgedFrontier, acc.frontier);
  assert.equal(needsUnconditionalSnapshot(state, viewA), false);

  // 4. Snapshot invalidated mid-flight by terminal event, then post-terminal succeeds.
  const f4 = deferred();
  const h4 = deferred();
  const p4 = runAsyncSnapshot(f4, h4);
  const term = noteRunTerminal(state, viewA, sub.attemptId, {
    turnId: 'turn-1',
    outcome: 'completed',
  });
  state = term.state;
  assert.equal(term.clearEtag, true);
  assert.equal(term.retainLivePartial, false);
  f4.resolve({kind: 'ok'});
  h4.resolve();
  const r4 = await p4;
  assert.equal(r4.result.allowApply, false);
  assert.equal(r4.result.satisfiesTerminalBarrier, false);
  assert.equal(r4.result.canonicalHandoffEligible, false);

  const f5 = deferred();
  const h5 = deferred();
  const p5 = runAsyncSnapshot(f5, h5);
  f5.resolve({kind: 'ok'});
  h5.resolve();
  const r5 = await p5;
  assert.equal(r5.result.allowApply, true);
  assert.equal(r5.result.satisfiesTerminalBarrier, true);
  assert.equal(r5.result.canonicalHandoffEligible, true);
  assert.equal(r5.result.retainLivePartial, false);

  // 5. Attach and reset invalidate any older tickets.
  const att = beginRunAttempt(state, viewA, {kind: 'attach', turnId: 'turn-2'});
  state = att.state;
  assert.equal(att.clearEtag, true);
  assert.equal(needsUnconditionalSnapshot(state, viewA), true);

  const f6 = deferred();
  const h6 = deferred();
  const p6 = runAsyncSnapshot(f6, h6);
  state = resetView(state, viewA);
  f6.resolve({kind: 'ok'});
  h6.resolve();
  const r6 = await p6;
  assert.equal(r6.result.allowApply, false);
  assert.equal(r6.check.reason, 'incarnation_mismatch');
});

test('two views/profiles, new run replacement, reset/reopen ABA guard, and reverse request resolution never cross-contaminate', () => {
  const masterView = 'root:s1';
  const profileView = 'root:s1#profile:fast';
  let state = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;

  const masterRun = beginRunAttempt(state, masterView, {kind: 'submit'});
  state = masterRun.state;
  state = bindRunTurnId(state, masterView, masterRun.attemptId, 't-master').state;

  const profileRun = beginRunAttempt(state, profileView, {kind: 'submit'});
  state = profileRun.state;
  state = bindRunTurnId(state, profileView, profileRun.attemptId, 't-profile').state;

  // Master input acceptance only affects masterView, not profileView.
  const masterAcc = noteAcceptedInput(state, masterView, masterRun.attemptId, {
    turn_id: 't-master',
    has_message: true,
    message_id: 'session-user-o1',
  });
  state = masterAcc.state;
  assert.equal(needsUnconditionalSnapshot(state, masterView), true);
  assert.equal(needsUnconditionalSnapshot(state, profileView), false);

  // Wrong view or wrong turn_id markers are ignored.
  const crossMarker = noteAcceptedInput(state, profileView, profileRun.attemptId, {
    turn_id: 't-master',
    has_message: true,
    message_id: 'session-user-o1',
  });
  assert.equal(crossMarker.ignored, true);
  assert.equal(needsUnconditionalSnapshot(crossMarker.state, profileView), false);

  // Reverse request resolution: req1 starts, req2 starts, req2 finishes (or errors), req1 finishes last -> req1 rejected.
  const req1 = beginSnapshotRequest(state, masterView);
  state = req1.state;
  const req2 = beginSnapshotRequest(state, masterView);
  state = req2.state;

  const req2Fail = completeSnapshotNonSuccess(state, req2.ticket, 'error');
  state = req2Fail.state;
  assert.equal(req2Fail.allowRememberEtag, false);
  assert.equal(needsUnconditionalSnapshot(state, masterView), true);

  const req1Late = applySnapshotSuccess(state, req1.ticket);
  assert.equal(req1Late.applied, false);
  assert.equal(req1Late.reason, 'superseded_by_newer_request');
  assert.equal(req1Late.allowApply, false);

  // Dispose and reopen same viewKey: ticket from before dispose cannot satisfy reopened view (no ABA reuse).
  const req3 = beginSnapshotRequest(state, masterView);
  state = req3.state;
  state = disposeView(state, masterView);
  assert.equal(isSnapshotTicketCurrent(state, req3.ticket).reason, 'disposed');
  const reopenedReq = beginSnapshotRequest(state, masterView);
  state = reopenedReq.state;
  assert.notEqual(reopenedReq.ticket.incarnation, req3.ticket.incarnation);
  assert.equal(applySnapshotSuccess(state, req3.ticket).applied, false);
  assert.equal(applySnapshotSuccess(state, reopenedReq.ticket).applied, true);

  // Replaced run in same view rejects old attempt callbacks and old terminal events.
  const nextRun = beginRunAttempt(state, masterView, {kind: 'submit'});
  state = nextRun.state;
  state = bindRunTurnId(state, masterView, nextRun.attemptId, 't-master-2').state;
  const oldTerm = noteRunTerminal(state, masterView, masterRun.attemptId, {
    turnId: 't-master',
    outcome: 'completed',
  });
  assert.equal(oldTerm.ignored, true);
  const wrongBind = bindRunTurnId(state, masterView, masterRun.attemptId, 't-late');
  assert.equal(wrongBind.bound, false);
});

test('304 Not Modified and error responses never satisfy accepted frontier or terminal handoff', () => {
  const viewKey = 'root:s2';
  let state = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;
  const run = beginRunAttempt(state, viewKey, {kind: 'submit'});
  state = run.state;
  state = bindRunTurnId(state, viewKey, run.attemptId, 'turn-304').state;
  state = noteAcceptedInput(state, viewKey, run.attemptId, {
    turn_id: 'turn-304',
    has_message: true,
    message_id: 'session-user-o1',
  }).state;
  state = noteRunTerminal(state, viewKey, run.attemptId, {
    turnId: 'turn-304',
    outcome: 'completed',
  }).state;

  const req304 = beginSnapshotRequest(state, viewKey);
  state = req304.state;
  const res304 = completeSnapshotNonSuccess(state, req304.ticket, 'not_modified');
  state = res304.state;
  assert.equal(res304.allowApply, false);
  assert.equal(res304.allowHydrate, false);
  assert.equal(res304.allowRememberEtag, false);
  assert.equal(res304.satisfiesTerminalBarrier, false);
  assert.equal(res304.canonicalHandoffEligible, false);
  assert.equal(needsUnconditionalSnapshot(state, viewKey), true);

  const req200 = beginSnapshotRequest(state, viewKey);
  state = req200.state;
  const res200 = applySnapshotSuccess(state, req200.ticket);
  assert.equal(res200.applied, true);
  assert.equal(res200.satisfiesTerminalBarrier, true);
  assert.equal(res200.canonicalHandoffEligible, true);
  assert.equal(needsUnconditionalSnapshot(res200.state, viewKey), false);
});

test('replaying identical or older markers is idempotent and does not starve in-flight post-marker snapshots', () => {
  const viewKey = 'root:s3';
  let state = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;
  const run = beginRunAttempt(state, viewKey, {kind: 'submit'});
  state = run.state;
  state = bindRunTurnId(state, viewKey, run.attemptId, 'turn-replay').state;

  const inputEvt = {
    turn_id: 'turn-replay',
    has_message: true,
    message_id: 'session-user-o1',
    client_message_id: 'tok-init',
  };
  const firstInput = noteAcceptedInput(state, viewKey, run.attemptId, inputEvt);
  state = firstInput.state;
  assert.equal(firstInput.applied, true);

  const steer2 = noteSteerEvent(state, viewKey, run.attemptId, {
    turn_id: 'turn-replay',
    sequence: 2,
    persisted_through: 2,
    has_message: true,
    message_id: 'session-user-o3',
    client_message_id: 'tok-s2',
  });
  state = steer2.state;
  assert.equal(steer2.applied, true);

  const closedState = noteSteerStateEvent(state, viewKey, run.attemptId, {
    turn_id: 'turn-replay',
    persisted_through: 2,
    closed: true,
    last: {
      sequence: 2,
      has_message: true,
      message_id: 'session-user-o3',
      client_message_id: 'tok-s2',
    },
  });
  state = closedState.state;
  assert.equal(closedState.applied, true);
  assert.equal(closedState.closed, true);

  // Start a valid post-marker snapshot.
  const snap = beginSnapshotRequest(state, viewKey);
  state = snap.state;

  // Replay identical input, older steer sequence 1, and older unclosed steer_state with persisted_through 1.
  const replayInput = noteAcceptedInput(state, viewKey, run.attemptId, inputEvt);
  state = replayInput.state;
  assert.equal(replayInput.applied, false);
  assert.equal(replayInput.replayed, true);
  assert.equal(replayInput.clearEtag, false);
  assert.equal(replayInput.requestRefresh, true);

  const replayOlderSteer = noteSteerEvent(state, viewKey, run.attemptId, {
    turn_id: 'turn-replay',
    sequence: 1,
    persisted_through: 1,
    has_message: true,
    message_id: 'session-user-o2',
  });
  state = replayOlderSteer.state;
  assert.equal(replayOlderSteer.applied, false);
  assert.equal(replayOlderSteer.replayed, true);
  assert.equal(replayOlderSteer.persistedThrough, 2);

  const replayOlderState = noteSteerStateEvent(state, viewKey, run.attemptId, {
    turn_id: 'turn-replay',
    persisted_through: 1,
    closed: false,
  });
  state = replayOlderState.state;
  assert.equal(replayOlderState.applied, false);
  assert.equal(replayOlderState.replayed, true);
  assert.equal(replayOlderState.persistedThrough, 2);
  assert.equal(replayOlderState.closed, true);

  // Legacy steer without exact fields requests refresh without invalidating snap.
  const legacySteer = noteSteerEvent(state, viewKey, run.attemptId, {
    turn_id: 'turn-replay',
    items: [{type: 'message', role: 'user'}],
  });
  state = legacySteer.state;
  assert.equal(legacySteer.legacy, true);
  assert.equal(legacySteer.requestRefresh, true);
  assert.equal(legacySteer.clearEtag, false);

  // In-flight post-marker snapshot MUST still succeed!
  const applied = applySnapshotSuccess(state, snap.ticket);
  assert.equal(applied.applied, true);
  assert.equal(applied.acknowledgedFrontier, closedState.frontier);

  // Distinct advanced watermark MUST invalidate an in-flight ticket.
  const preAdvance = beginSnapshotRequest(applied.state, viewKey);
  state = preAdvance.state;
  const steer3 = noteSteerStateEvent(state, viewKey, run.attemptId, {
    turn_id: 'turn-replay',
    persisted_through: 3,
  });
  state = steer3.state;
  assert.equal(steer3.applied, true);
  assert.equal(isSnapshotTicketCurrent(state, preAdvance.ticket).reason, 'generation_stale');
});

test('aborted/disconnected terminal barrier retains partial content across fresh post-terminal snapshot', () => {
  for (const outcome of ['aborted', 'disconnected']) {
    let state = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;
    const viewKey = `root:${outcome}`;
    const run = beginRunAttempt(state, viewKey, {kind: 'submit'});
    state = run.state;
    state = noteRunTerminal(state, viewKey, run.attemptId, {outcome}).state;

    const req = beginSnapshotRequest(state, viewKey);
    state = req.state;
    const res = applySnapshotSuccess(state, req.ticket);
    assert.equal(res.applied, true);
    assert.equal(res.satisfiesTerminalBarrier, true);
    assert.equal(res.canonicalHandoffEligible, false);
    assert.equal(res.retainLivePartial, true);
  }
});

test('failed terminal is a completed turn: it hands off across a fresh post-terminal snapshot unless the caller explicitly retains the partial', () => {
  for (const [retainPartialContent, handoff] of [[undefined, true], [false, true], [true, false]]) {
    let state = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;
    const viewKey = `root:failed:${String(retainPartialContent)}`;
    const run = beginRunAttempt(state, viewKey, {kind: 'submit'});
    state = run.state;
    state = noteRunTerminal(state, viewKey, run.attemptId, {
      outcome: 'failed',
      serverEnded: true,
      ...(retainPartialContent === undefined ? {} : {retainPartialContent}),
    }).state;

    const req = beginSnapshotRequest(state, viewKey);
    state = req.state;
    const res = applySnapshotSuccess(state, req.ticket);
    assert.equal(res.applied, true);
    assert.equal(res.satisfiesTerminalBarrier, true);
    assert.equal(res.canonicalHandoffEligible, handoff, String(retainPartialContent));
    assert.equal(res.retainLivePartial, !handoff, String(retainPartialContent));
  }
});

test('unknown server turn cannot be implicitly bound by markers before bindRunTurnId', () => {
  let state = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;
  const viewKey = 'root:unbound';
  const run = beginRunAttempt(state, viewKey, {kind: 'submit'});
  state = run.state;

  const beforeBind = noteAcceptedInput(state, viewKey, run.attemptId, {
    turn_id: 'turn-xyz',
    has_message: true,
    message_id: 'session-user-o1',
  });
  assert.equal(beforeBind.ignored, true);
  assert.equal(beforeBind.applied, false);

  state = bindRunTurnId(state, viewKey, run.attemptId, 'turn-xyz').state;
  const afterBind = noteAcceptedInput(state, viewKey, run.attemptId, {
    turn_id: 'turn-xyz',
    has_message: true,
    message_id: 'session-user-o1',
  });
  assert.equal(afterBind.ignored, false);
  assert.equal(afterBind.applied, true);
});

test('server-end evidence is separate from the terminal outcome and needs its own post-confirmation ticket', () => {
  const view = 'root:s1';
  let state = beginRunAttempt(EMPTY_TRANSCRIPT_SNAPSHOT_STATE, view, {kind: 'attach', turnId: 'turn-1'}).state;
  const attemptId = state.views[view].activeAttempt.attemptId;
  // Local terminal only: a later ticket satisfies the terminal barrier but not the server-end barrier.
  state = noteRunTerminal(state, view, attemptId, {outcome: 'aborted'}).state;
  assert.equal(state.views[view].lastTerminal.serverEndFrontier, undefined);
  let started = beginSnapshotRequest(state, view);
  let applied = applySnapshotSuccess(started.state, started.ticket);
  assert.equal(applied.satisfiesTerminalBarrier, true);
  assert.equal(applied.satisfiesServerEndBarrier, false);
  state = applied.state;

  // A ticket begun before the confirmation is stale afterwards and could not satisfy it anyway.
  const early = beginSnapshotRequest(state, view);
  assert.equal(confirmRunServerEnd(early.state, view, attemptId, {turnId: 'turn-2'}).applied, false);
  assert.equal(confirmRunServerEnd(early.state, view, attemptId + 1).applied, false);
  const confirmed = confirmRunServerEnd(early.state, view, attemptId, {turnId: 'turn-1'});
  assert.equal(confirmed.applied, true);
  assert.equal(confirmed.clearEtag, true);
  assert.equal(confirmed.requestRefresh, true);
  assert.equal(confirmed.state.views[view].lastTerminal.outcome, 'aborted');
  assert.equal(confirmed.state.views[view].lastTerminal.serverEndFrontier, confirmed.frontier);
  assert.equal(needsUnconditionalSnapshot(confirmed.state, view), true);
  assert.equal(applySnapshotSuccess(confirmed.state, early.ticket).applied, false);
  const repeat = confirmRunServerEnd(confirmed.state, view, attemptId, {turnId: 'turn-1'});
  assert.equal(repeat.applied, false);
  assert.equal(repeat.ignored, false);
  assert.equal(repeat.state, confirmed.state);

  started = beginSnapshotRequest(confirmed.state, view);
  applied = applySnapshotSuccess(started.state, started.ticket);
  assert.equal(applied.satisfiesServerEndBarrier, true);
  assert.equal(needsUnconditionalSnapshot(applied.state, view), false);

  // Evidence recorded with the terminal itself: the terminal frontier is the server-end frontier.
  let direct = beginRunAttempt(EMPTY_TRANSCRIPT_SNAPSHOT_STATE, view, {kind: 'submit'}).state;
  direct = noteRunTerminal(direct, view, direct.views[view].activeAttempt.attemptId, {outcome: 'unknown', serverEnded: true}).state;
  assert.equal(direct.views[view].lastTerminal.serverEndFrontier, direct.views[view].lastTerminal.terminalFrontier);
  // Non-success results never satisfy it.
  const nonSuccess = beginSnapshotRequest(direct, view);
  assert.equal(completeSnapshotNonSuccess(nonSuccess.state, nonSuccess.ticket, 'not_modified').satisfiesServerEndBarrier, false);
});
