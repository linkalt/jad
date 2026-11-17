import assert from 'node:assert/strict';
import test from 'node:test';

import {
  EMPTY_PENDING_RUN_INPUTS_STATE,
  applyInputAcceptedMarker,
  applySteerDroppedMarker,
  applySteerMarker,
  applySteerStateMarker,
  beginPendingRunAttempt,
  bindPendingRunTurnId,
  clearPendingInputsForView,
  enqueuePendingInitiatingInput,
  enqueuePendingSteerInput,
  failPendingInputRequest,
  reconcilePendingInputs,
  recordSteerEnqueued,
} from './pending-run-inputs.ts';

function makeUserMsg(id, text, extras = {}) {
  return {
    id,
    sender: 'user',
    text,
    timestamp: '12:00',
    ...extras,
  };
}

test('initiating and multiple steers preserve equal-text inputs, attachments, and immutability without guessed deduplication', () => {
  const viewKey = 'root:s1';
  let state = EMPTY_PENDING_RUN_INPUTS_STATE;
  state = beginPendingRunAttempt(state, {viewKey, attemptId: 1});

  const sentImages = Object.freeze(['data:image/png;base64,AAA']);
  const sentFiles = Object.freeze(['notes.txt']);
  const initMsg = Object.freeze({
    id: 'local-init',
    sender: 'user',
    text: 'same text',
    timestamp: '12:00',
    sentImages,
    sentFiles,
  });
  const steerMsg1 = Object.freeze(makeUserMsg('local-s1', 'same text'));
  const steerMsg2 = Object.freeze(makeUserMsg('local-s2', 'same text'));

  state = enqueuePendingInitiatingInput(state, {
    viewKey,
    attemptId: 1,
    localId: 'local-init',
    clientMessageId: 'cid-init',
    message: initMsg,
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 'local-s1',
    clientMessageId: 'cid-s1',
    message: steerMsg1,
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 'local-s2',
    clientMessageId: 'cid-s2',
    message: steerMsg2,
  });
  state = bindPendingRunTurnId(state, viewKey, 1, 'turn-1');

  // Canonical contains ONE equal-text row matching ONLY cid-init.
  const canonical1 = Object.freeze([
    makeUserMsg('session-user-o1', 'same text', {
      ui: {turnId: 'turn-1', clientMessageId: 'cid-init', kind: 'user'},
    }),
  ]);

  const r1 = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: canonical1,
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 0,
    attemptId: 1,
  });
  state = r1.state;
  assert.deepEqual(r1.retiredLocalIds, ['local-init']);
  assert.equal(r1.remainingCount, 2);
  assert.deepEqual(
    r1.messages.map(m => m.id),
    ['session-user-o1', 'local-s1', 'local-s2'],
  );

  // Canonical with NO ui metadata and NO markers keeps equal-text steers unresolved (no text match).
  const canonicalNoMeta = [
    makeUserMsg('session-user-o1', 'same text'),
    makeUserMsg('session-user-o2', 'same text'),
  ];
  const r2 = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: canonicalNoMeta,
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 0,
    attemptId: 1,
  });
  assert.equal(r2.retiredLocalIds.length, 0);
  assert.equal(r2.remainingCount, 2);

  // Preserved attachment arrays were cloned without mutating frozen inputs.
  const beforeReconcile = reconcilePendingInputs(
    enqueuePendingInitiatingInput(
      beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {viewKey, attemptId: 2}),
      {
        viewKey,
        attemptId: 2,
        localId: 'local-img',
        message: initMsg,
      },
    ),
    {
      viewKey,
      canonicalMessages: [],
      isApplicableFullSnapshot: true,
      snapshotCapturedFrontier: 0,
      attemptId: 2,
    },
  );
  assert.deepEqual(beforeReconcile.messages[0].sentImages, ['data:image/png;base64,AAA']);
  assert.deepEqual(beforeReconcile.messages[0].sentFiles, ['notes.txt']);
  assert.notEqual(beforeReconcile.messages[0].sentImages, sentImages);
});

test('missing or corrupt UI metadata still reconciles via causally owned exact message_id, while conflicting turnId and ambiguous tokens are rejected', () => {
  const viewKey = 'root:s2';
  let state = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 1,
    turnId: 'turn-owned',
  });
  state = enqueuePendingInitiatingInput(state, {
    viewKey,
    attemptId: 1,
    localId: 'local-1',
    clientMessageId: 'tok-dup',
    message: makeUserMsg('local-1', 'first'),
  });

  // Conflicting row turnId on a canonical row with same clientMessageId does NOT match.
  const conflictingTurnSnapshot = [
    makeUserMsg('session-user-o99', 'first', {
      ui: {turnId: 'turn-other', clientMessageId: 'tok-dup', kind: 'user'},
    }),
  ];
  const rConflict = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: conflictingTurnSnapshot,
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 1,
    attemptId: 1,
  });
  assert.equal(rConflict.remainingCount, 1);

  // Input marker gives exact message_id; snapshot has corrupt/missing ui metadata -> still matches!
  state = applyInputAcceptedMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 1,
    event: {
      turn_id: 'turn-owned',
      has_message: true,
      message_id: 'session-user-o5',
    },
  }).state;
  const noMetaCanonical = [makeUserMsg('session-user-o5', 'first')];
  const rExact = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: noMetaCanonical,
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 1,
    attemptId: 1,
  });
  assert.deepEqual(rExact.retiredLocalIds, ['local-1']);
  assert.equal(rExact.remainingCount, 0);

  // Ambiguous clientMessageId across two pending entries keeps both unresolved rather than collapsing.
  let ambState = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 2,
    turnId: 'turn-amb',
  });
  ambState = enqueuePendingSteerInput(ambState, {
    viewKey,
    attemptId: 2,
    localId: 's1',
    clientMessageId: 'shared-tok',
    message: makeUserMsg('s1', 'steer 1'),
  });
  ambState = enqueuePendingSteerInput(ambState, {
    viewKey,
    attemptId: 2,
    localId: 's2',
    clientMessageId: 'shared-tok',
    message: makeUserMsg('s2', 'steer 2'),
  });
  const ambRes = reconcilePendingInputs(ambState, {
    viewKey,
    canonicalMessages: [
      makeUserMsg('session-user-o10', 'steer 1', {
        ui: {turnId: 'turn-amb', clientMessageId: 'shared-tok', kind: 'steer'},
      }),
    ],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 1,
    attemptId: 2,
  });
  assert.equal(ambRes.retiredLocalIds.length, 0);
  assert.equal(ambRes.remainingCount, 2);
});

test('causal ordering: watermark before late 202, 202 before marker, replay, gaps, safe-integer bounds, and pre-append vs post-append snapshots', () => {
  const viewKey = 'root:s3';
  let state = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 1,
    turnId: 'turn-causal',
  });

  // Enqueue 3 steers; steer A will get SSE steer_state BEFORE HTTP 202 arrives.
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 'sA',
    clientMessageId: 'tok-a',
    message: makeUserMsg('sA', 'A'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 'sB',
    clientMessageId: 'tok-b',
    message: makeUserMsg('sB', 'B'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 'sC',
    clientMessageId: 'tok-c',
    message: makeUserMsg('sC', 'C'),
  });

  // Intermediate notification lost; reconnect steer_state reports persisted_through: 2 at frontier 5.
  state = applySteerStateMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 5,
    event: {
      turn_id: 'turn-causal',
      persisted_through: 2,
    },
  }).state;

  // Before HTTP 202 arrives, sA/sB/sC still have unknown sequences -> cannot retire even on paged snapshot at frontier 5.
  const pre202Snap = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 5,
    attemptId: 1,
  });
  assert.equal(pre202Snap.remainingCount, 3);
  state = pre202Snap.state;

  // Late HTTP 202s arrive: sA gets seq 1 (<= 2), sB gets invalid seq 0 (ignored -> unknown), sC gets MAX_SAFE_INTEGER (> 2).
  state = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 'sA',
    sequence: 1,
  }).state;
  state = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 'sB',
    sequence: 0, // invalid sequence must stay undefined, not 0!
  }).state;
  state = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 'sC',
    sequence: Number.MAX_SAFE_INTEGER,
  }).state;

  // Older watermark replay (persisted_through: 1) must never regress watermark 2.
  state = applySteerStateMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 6,
    event: {turn_id: 'turn-causal', persisted_through: 1},
  }).state;

  // Pre-append snapshot (frontier 4 < 5) CANNOT retire sA even though sA has seq 1 <= 2!
  const preAppendSnap = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 4,
    attemptId: 1,
  });
  assert.equal(preAppendSnap.remainingCount, 3);

  // Stale/non-applicable snapshot (isApplicableFullSnapshot: false) at frontier 10 CANNOT retire sA.
  const staleSnap = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: [],
    isApplicableFullSnapshot: false,
    snapshotCapturedFrontier: 10,
    attemptId: 1,
  });
  assert.equal(staleSnap.remainingCount, 3);

  // Applicable post-append snapshot (frontier 5 >= 5) with paged-away rows retires sA (seq 1 <= 2),
  // while keeping sB (unknown seq) and sC (MAX_SAFE_INTEGER > 2).
  const postAppendSnap = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 5,
    attemptId: 1,
  });
  state = postAppendSnap.state;
  assert.deepEqual(postAppendSnap.retiredLocalIds, ['sA']);
  assert.equal(postAppendSnap.remainingCount, 2);

  // Advance watermark to MAX_SAFE_INTEGER and give sB real seq 2 -> post-append snapshot retires both!
  state = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 'sB',
    sequence: 2,
  }).state;
  state = applySteerMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 8,
    event: {
      turn_id: 'turn-causal',
      persisted_through: Number.MAX_SAFE_INTEGER,
    },
  }).state;
  const finalSnap = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 8,
    attemptId: 1,
  });
  assert.deepEqual(finalSnap.retiredLocalIds, ['sB', 'sC']);
  assert.equal(finalSnap.remainingCount, 0);
});

test('missing has_message boolean is not positive append evidence; explicit has_message false retires on post-append snapshot', () => {
  const viewKey = 'root:s4';
  let state = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 1,
    turnId: 'turn-hasmsg',
  });
  state = enqueuePendingInitiatingInput(state, {
    viewKey,
    attemptId: 1,
    localId: 'init-1',
    message: makeUserMsg('init-1', 'hi'),
  });

  // Missing has_message (undefined) -> NOT positive append evidence.
  state = applyInputAcceptedMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 1,
    event: {turn_id: 'turn-hasmsg'},
  }).state;
  const rMissing = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 1,
    attemptId: 1,
  });
  assert.equal(rMissing.remainingCount, 1);

  // Explicit has_message: false -> positive append evidence of no visible user row.
  state = applyInputAcceptedMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 2,
    event: {turn_id: 'turn-hasmsg', has_message: false},
  }).state;
  const rFalse = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 2,
    attemptId: 1,
  });
  assert.deepEqual(rFalse.retiredLocalIds, ['init-1']);
  assert.equal(rFalse.remainingCount, 0);
});

test('closed queue + final watermark, structured tri-state drops, replay protection, and legacy drop hints', () => {
  const viewKey = 'root:s5';
  let state = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 1,
    turnId: 'turn-drop',
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's1',
    clientMessageId: 'tok-1',
    message: makeUserMsg('s1', 'saved prefix'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's2',
    clientMessageId: 'tok-2',
    message: makeUserMsg('s2', 'unsaved suffix'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's3',
    clientMessageId: 'tok-3',
    message: makeUserMsg('s3', 'unknown seq'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's4',
    clientMessageId: 'tok-4',
    message: makeUserMsg('s4', 'write failed'),
  });

  state = recordSteerEnqueued(state, {viewKey, attemptId: 1, localId: 's1', sequence: 1}).state;
  state = recordSteerEnqueued(state, {viewKey, attemptId: 1, localId: 's2', sequence: 2}).state;
  // s3 has NO sequence yet; s4 has seq 3.
  state = recordSteerEnqueued(state, {viewKey, attemptId: 1, localId: 's4', sequence: 3}).state;

  // Legacy raw steer_dropped (no messages array) acts as refresh hint only and drops nothing.
  const legacyDrop = applySteerDroppedMarker(state, {
    viewKey,
    attemptId: 1,
    event: {turn_id: 'turn-drop', inputs: ['saved prefix', 'unsaved suffix']},
  });
  assert.equal(legacyDrop.legacyRefreshHint, true);
  assert.equal(legacyDrop.dispositions.length, 0);

  // Structured steer_dropped: s4 failed write (write_failed: true), plus an uncorrelatable empty slot,
  // plus a spurious drop claiming s1 (already covered later or proven) -> test tri-state write_failed first!
  const dropRes = applySteerDroppedMarker(state, {
    viewKey,
    attemptId: 1,
    event: {
      turn_id: 'turn-drop',
      messages: [
        {},
        {sequence: 3, client_message_id: 'tok-4', write_failed: true},
      ],
    },
  });
  state = dropRes.state;
  assert.equal(dropRes.dispositions.length, 1);
  assert.equal(dropRes.dispositions[0].localId, 's4');
  assert.equal(dropRes.dispositions[0].outcome, 'write_failed');
  assert.equal(dropRes.dispositions[0].writeFailed, true);

  // Closed queue with final persisted_through: 1 splits s1 (prefix) from s2 (unsaved suffix) while s3 (unknown seq) stays unresolved!
  const closedRes = applySteerStateMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 4,
    event: {
      turn_id: 'turn-drop',
      persisted_through: 1,
      closed: true,
    },
  });
  state = closedRes.state;
  assert.equal(closedRes.dispositions.length, 1);
  assert.equal(closedRes.dispositions[0].localId, 's2');
  assert.equal(closedRes.dispositions[0].outcome, 'dropped');
  assert.equal(closedRes.dispositions[0].writeFailed, undefined);
  assert.equal(closedRes.dispositions[0].reason, 'queue_closed_unsaved_suffix');

  // Repeated/late protocol callbacks (replayed steer_state, replayed steer_dropped,
  // late recordSteerEnqueued, or failPendingInputRequest) for retired s2/s4 are no-ops and
  // cannot resurrect them or emit duplicate dispositions.
  const replayClosedS2 = applySteerStateMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 5,
    event: {turn_id: 'turn-drop', persisted_through: 1, closed: true},
  });
  assert.equal(replayClosedS2.dispositions.length, 0);
  const replayDropS4 = applySteerDroppedMarker(replayClosedS2.state, {
    viewKey,
    attemptId: 1,
    event: {
      turn_id: 'turn-drop',
      messages: [{sequence: 3, client_message_id: 'tok-4', write_failed: true}],
    },
  });
  assert.equal(replayDropS4.dispositions.length, 0);
  const late202S2 = recordSteerEnqueued(replayDropS4.state, {
    viewKey,
    attemptId: 1,
    localId: 's2',
    sequence: 2,
  });
  assert.equal(late202S2.matched, false);
  const lateFailS4 = failPendingInputRequest(late202S2.state, {
    viewKey,
    attemptId: 1,
    localId: 's4',
    reason: 'late_timeout',
  });
  assert.equal(lateFailS4.disposition, undefined);
  assert.equal(lateFailS4.state.views[viewKey].entries.some(e => e.localId === 's2' || e.localId === 's4'), false);

  // Spurious/reordered drop against already-proven s1 (seq 1 <= persisted_through 1) cannot demote proven persistence.
  const spuriousDropS1 = applySteerDroppedMarker(state, {
    viewKey,
    attemptId: 1,
    event: {
      turn_id: 'turn-drop',
      messages: [{sequence: 1, client_message_id: 'tok-1', write_failed: false}],
    },
  });
  assert.equal(spuriousDropS1.dispositions.length, 0);

  // Late HTTP 202 for unknown-seq s3 arrives with seq 4 (> persisted_through 1 on closed queue) -> explicit drop!
  const late202S3 = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 's3',
    sequence: 4,
  });
  state = late202S3.state;
  assert.equal(late202S3.disposition?.localId, 's3');
  assert.equal(late202S3.disposition?.outcome, 'dropped');
  assert.equal(late202S3.disposition?.writeFailed, undefined);

  // Tri-state write_failed: false vs omitted (undefined).
  let state2 = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:tri',
    attemptId: 1,
    turnId: 'turn-tri',
  });
  state2 = enqueuePendingSteerInput(state2, {
    viewKey: 'root:tri',
    attemptId: 1,
    localId: 'a',
    clientMessageId: 'c-a',
    message: makeUserMsg('a', 'a'),
  });
  state2 = enqueuePendingSteerInput(state2, {
    viewKey: 'root:tri',
    attemptId: 1,
    localId: 'b',
    clientMessageId: 'c-b',
    message: makeUserMsg('b', 'b'),
  });
  const triDrop = applySteerDroppedMarker(state2, {
    viewKey: 'root:tri',
    attemptId: 1,
    event: {
      turn_id: 'turn-tri',
      messages: [
        {client_message_id: 'c-a', write_failed: false},
        {client_message_id: 'c-b'},
      ],
    },
  });
  assert.equal(triDrop.dispositions[0].writeFailed, false);
  assert.equal('writeFailed' in triDrop.dispositions[1], false);

  // Older/other-owner markers cannot affect a newer attempt, and failPendingInputRequest only fails unproven entries.
  let state3 = beginPendingRunAttempt(state, {
    viewKey,
    attemptId: 2,
    turnId: 'turn-newer',
  });
  state3 = enqueuePendingSteerInput(state3, {
    viewKey,
    attemptId: 2,
    localId: 'new-steer',
    message: makeUserMsg('new-steer', 'fresh'),
  });
  const oldOwnerMarker = applySteerStateMarker(state3, {
    viewKey,
    attemptId: 1,
    frontier: 1,
    event: {turn_id: 'turn-drop', persisted_through: 0, closed: true},
  });
  assert.equal(oldOwnerMarker.applied, false);
  const reqFail = failPendingInputRequest(state3, {
    viewKey,
    attemptId: 2,
    localId: 'new-steer',
    reason: 'network_error',
  });
  assert.equal(reqFail.disposition?.outcome, 'request_failed');
  assert.equal(reqFail.disposition?.reason, 'network_error');

  state3 = clearPendingInputsForView(reqFail.state, viewKey);
  assert.equal(state3.views[viewKey], undefined);
});

test('SSE steer and steer_dropped arriving before HTTP 202 correlate by client_message_id or buffered sequence without resurrection', () => {
  const viewKey = 'root:s6';
  let state = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 1,
    turnId: 'turn-pre202',
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's-fast',
    clientMessageId: 'tok-fast',
    message: makeUserMsg('s-fast', 'fast steer'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's-drop-cid',
    clientMessageId: 'tok-drop',
    message: makeUserMsg('s-drop-cid', 'dropped by cid before 202'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's-drop-seq',
    clientMessageId: 'tok-drop-seq',
    message: makeUserMsg('s-drop-seq', 'dropped by seq before 202'),
  });

  // 1. SSE steer arrives BEFORE HTTP 202 with sequence + client_message_id + exact message_id.
  state = applySteerMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 1,
    event: {
      turn_id: 'turn-pre202',
      sequence: 1,
      persisted_through: 1,
      client_message_id: 'tok-fast',
      has_message: true,
      message_id: 'session-user-o2',
    },
  }).state;
  const sFast = state.views[viewKey].entries.find(e => e.localId === 's-fast');
  assert.equal(sFast?.sequence, 1);
  assert.equal(sFast?.persistedMessageId, 'session-user-o2');
  assert.equal(sFast?.provenPersisted, true);

  // 2. SSE steer_dropped arrives BEFORE HTTP 202 for s-drop-cid (matched immediately) and s-drop-seq (seq-only buffered).
  const preDrop = applySteerDroppedMarker(state, {
    viewKey,
    attemptId: 1,
    event: {
      turn_id: 'turn-pre202',
      messages: [
        {sequence: 2, client_message_id: 'tok-drop', write_failed: true},
        {sequence: 3, write_failed: false},
      ],
    },
  });
  state = preDrop.state;
  assert.equal(preDrop.dispositions.length, 1);
  assert.equal(preDrop.dispositions[0].localId, 's-drop-cid');
  assert.equal(preDrop.dispositions[0].outcome, 'write_failed');
  assert.equal(preDrop.dispositions[0].writeFailed, true);

  // Late HTTP 202 for s-drop-cid does not resurrect it; late HTTP 202 for s-drop-seq triggers buffered drop!
  const late202Cid = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 's-drop-cid',
    sequence: 2,
  });
  assert.equal(late202Cid.matched, false);

  const late202Seq = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 's-drop-seq',
    sequence: 3,
  });
  state = late202Seq.state;
  assert.equal(late202Seq.matched, true);
  assert.equal(late202Seq.disposition?.localId, 's-drop-seq');
  assert.equal(late202Seq.disposition?.outcome, 'dropped');
  assert.equal(late202Seq.disposition?.writeFailed, false);

  // Late HTTP 202 for s-fast joins cleanly and retires on post-append snapshot even without visible row.
  state = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 's-fast',
    sequence: 1,
  }).state;
  const reconciled = reconcilePendingInputs(state, {
    viewKey,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 1,
    attemptId: 1,
  });
  assert.deepEqual(reconciled.retiredLocalIds, ['s-fast']);
  assert.equal(reconciled.remainingCount, 0);
});


test('S14-R1: retained open watermark + watermark-less closed frame does not drop suffix until valid paired final state arrives', () => {
  const viewKey = 'root:r1-a';
  let state = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 1,
    turnId: 'turn-r1',
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's1',
    clientMessageId: 'tok-1',
    message: makeUserMsg('s1', 'seq 1'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's2',
    clientMessageId: 'tok-2',
    message: makeUserMsg('s2', 'seq 2'),
  });
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's3-late',
    clientMessageId: 'tok-3',
    message: makeUserMsg('s3-late', 'seq 3 late 202'),
  });
  state = recordSteerEnqueued(state, {viewKey, attemptId: 1, localId: 's1', sequence: 1}).state;
  state = recordSteerEnqueued(state, {viewKey, attemptId: 1, localId: 's2', sequence: 2}).state;

  // 1. Prior open watermark persisted_through: 1, then closed: true WITHOUT persisted_through.
  state = applySteerStateMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 1,
    event: {turn_id: 'turn-r1', persisted_through: 1},
  }).state;
  const invalidClosed = applySteerStateMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 2,
    event: {turn_id: 'turn-r1', closed: true, persisted_through: -1},
  });
  assert.equal(invalidClosed.dispositions.length, 0);
  const incompleteClosed = applySteerStateMarker(invalidClosed.state, {
    viewKey,
    attemptId: 1,
    frontier: 2,
    event: {turn_id: 'turn-r1', closed: true},
  });
  state = incompleteClosed.state;
  assert.equal(incompleteClosed.dispositions.length, 0);
  assert.equal(state.views[viewKey].steerClosed, true);
  assert.equal(state.views[viewKey].finalClosedPersistedThrough, undefined);
  assert.equal(state.views[viewKey].entries.some(e => e.localId === 's2'), true);

  // Late HTTP 202 for s3-late MUST NOT drop when only an incomplete closure was seen.
  const late202Incomplete = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 's3-late',
    sequence: 3,
  });
  state = late202Incomplete.state;
  assert.equal(late202Incomplete.disposition, undefined);
  assert.equal(state.views[viewKey].entries.some(e => e.localId === 's3-late'), true);

  // 2. Reverse order on a second view: closed: true without watermark, then older open watermark.
  let stateB = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:r1-b',
    attemptId: 1,
    turnId: 'turn-r1b',
  });
  stateB = enqueuePendingSteerInput(stateB, {
    viewKey: 'root:r1-b',
    attemptId: 1,
    localId: 'b2',
    message: makeUserMsg('b2', 'b2'),
  });
  stateB = enqueuePendingSteerInput(stateB, {
    viewKey: 'root:r1-b',
    attemptId: 1,
    localId: 'b3-late',
    message: makeUserMsg('b3-late', 'b3'),
  });
  stateB = recordSteerEnqueued(stateB, {viewKey: 'root:r1-b', attemptId: 1, localId: 'b2', sequence: 2}).state;
  stateB = applySteerStateMarker(stateB, {
    viewKey: 'root:r1-b',
    attemptId: 1,
    frontier: 1,
    event: {turn_id: 'turn-r1b', closed: true},
  }).state;
  const openAfterClosed = applySteerStateMarker(stateB, {
    viewKey: 'root:r1-b',
    attemptId: 1,
    frontier: 2,
    event: {turn_id: 'turn-r1b', persisted_through: 1},
  });
  stateB = openAfterClosed.state;
  assert.equal(openAfterClosed.dispositions.length, 0);
  const lateB3 = recordSteerEnqueued(stateB, {
    viewKey: 'root:r1-b',
    attemptId: 1,
    localId: 'b3-late',
    sequence: 3,
  });
  assert.equal(lateB3.disposition, undefined);

  // 3. Subsequent valid paired final state (closed: true + persisted_through: 1) splits prefix/suffix.
  const pairedFinal = applySteerStateMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 3,
    event: {turn_id: 'turn-r1', closed: true, persisted_through: 1},
  });
  state = pairedFinal.state;
  assert.deepEqual(
    pairedFinal.dispositions.map(d => d.localId),
    ['s2', 's3-late'],
  );
  assert.equal(state.views[viewKey].finalClosedPersistedThrough, 1);
  assert.deepEqual(
    state.views[viewKey].entries.map(e => e.localId),
    ['s1'],
  );

  // Older replay (closed: false, persisted_through: 0) cannot reopen or undo proven final state.
  state = applySteerStateMarker(state, {
    viewKey,
    attemptId: 1,
    frontier: 4,
    event: {turn_id: 'turn-r1', closed: false, persisted_through: 0},
  }).state;
  assert.equal(state.views[viewKey].steerClosed, true);
  assert.equal(state.views[viewKey].finalClosedPersistedThrough, 1);
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's4-late',
    message: makeUserMsg('s4-late', 's4'),
  });
  const late202AfterReplay = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 's4-late',
    sequence: 4,
  });
  assert.equal(late202AfterReplay.disposition?.outcome, 'dropped');
  assert.equal(late202AfterReplay.disposition?.reason, 'queue_closed_unsaved_suffix');

  // 4. Valid paired closed: true + persisted_through: 0 drops sequence >= 1.
  let stateZero = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:r1-zero',
    attemptId: 1,
    turnId: 'turn-zero',
  });
  stateZero = enqueuePendingSteerInput(stateZero, {
    viewKey: 'root:r1-zero',
    attemptId: 1,
    localId: 'z1',
    message: makeUserMsg('z1', 'z1'),
  });
  stateZero = recordSteerEnqueued(stateZero, {
    viewKey: 'root:r1-zero',
    attemptId: 1,
    localId: 'z1',
    sequence: 1,
  }).state;
  const zeroFinal = applySteerStateMarker(stateZero, {
    viewKey: 'root:r1-zero',
    attemptId: 1,
    frontier: 1,
    event: {turn_id: 'turn-zero', closed: true, persisted_through: 0},
  });
  assert.equal(zeroFinal.dispositions.length, 1);
  assert.equal(zeroFinal.dispositions[0].localId, 'z1');
  assert.equal(zeroFinal.dispositions[0].reason, 'queue_closed_unsaved_suffix');
});

test('S14-R2: late 202 joins positive watermark/append evidence before drops, and frontier attaches only to actual positive evidence', () => {
  // Case A: drop-before-watermark-before-202 with unknown sequence (never demotes saved input).
  const vkA = 'root:r2-a';
  let stateA = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: vkA,
    attemptId: 1,
    turnId: 'turn-r2a',
  });
  stateA = enqueuePendingSteerInput(stateA, {
    viewKey: vkA,
    attemptId: 1,
    localId: 's-wm',
    clientMessageId: 'tok-wm',
    message: makeUserMsg('s-wm', 'saved by watermark'),
  });
  stateA = applySteerDroppedMarker(stateA, {
    viewKey: vkA,
    attemptId: 1,
    event: {turn_id: 'turn-r2a', messages: [{sequence: 2, write_failed: false}]},
  }).state;
  stateA = applySteerStateMarker(stateA, {
    viewKey: vkA,
    attemptId: 1,
    frontier: 5,
    event: {turn_id: 'turn-r2a', persisted_through: 2},
  }).state;
  const joinA = recordSteerEnqueued(stateA, {
    viewKey: vkA,
    attemptId: 1,
    localId: 's-wm',
    sequence: 2,
  });
  stateA = joinA.state;
  assert.equal(joinA.matched, true);
  assert.equal(joinA.disposition, undefined);
  assert.equal(stateA.views[vkA].entries[0]?.provenPersisted, true);
  // Replay of drop after join also cannot demote.
  const replayDropA = applySteerDroppedMarker(stateA, {
    viewKey: vkA,
    attemptId: 1,
    event: {turn_id: 'turn-r2a', messages: [{sequence: 2, client_message_id: 'tok-wm', write_failed: true}]},
  });
  assert.equal(replayDropA.dispositions.length, 0);

  // Case B: drop-before-positive-steer-before-202 and reversed positive-steer-before-drop-before-202.
  const vkB = 'root:r2-b';
  let stateB = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: vkB,
    attemptId: 1,
    turnId: 'turn-r2b',
  });
  stateB = enqueuePendingSteerInput(stateB, {
    viewKey: vkB,
    attemptId: 1,
    localId: 's-pos1',
    clientMessageId: 'tok-pos1',
    message: makeUserMsg('s-pos1', 'drop then pos'),
  });
  stateB = enqueuePendingSteerInput(stateB, {
    viewKey: vkB,
    attemptId: 1,
    localId: 's-pos2',
    clientMessageId: 'tok-pos2',
    message: makeUserMsg('s-pos2', 'pos then drop'),
  });
  // Drop for seq 2 arrives before positive steer for seq 2.
  stateB = applySteerDroppedMarker(stateB, {
    viewKey: vkB,
    attemptId: 1,
    event: {turn_id: 'turn-r2b', messages: [{sequence: 2, write_failed: false}]},
  }).state;
  stateB = applySteerMarker(stateB, {
    viewKey: vkB,
    attemptId: 1,
    frontier: 3,
    event: {turn_id: 'turn-r2b', sequence: 2, has_message: true, message_id: 'session-user-o20'},
  }).state;
  // Positive steer for seq 3 arrives BEFORE drop carrying both seq 3 and tok-pos2.
  stateB = applySteerMarker(stateB, {
    viewKey: vkB,
    attemptId: 1,
    frontier: 4,
    event: {turn_id: 'turn-r2b', sequence: 3, has_message: false},
  }).state;
  const revDrop = applySteerDroppedMarker(stateB, {
    viewKey: vkB,
    attemptId: 1,
    event: {
      turn_id: 'turn-r2b',
      messages: [{sequence: 3, client_message_id: 'tok-pos2', write_failed: false}],
    },
  });
  stateB = revDrop.state;
  assert.equal(revDrop.dispositions.length, 0);

  const joinB1 = recordSteerEnqueued(stateB, {viewKey: vkB, attemptId: 1, localId: 's-pos1', sequence: 2});
  stateB = joinB1.state;
  assert.equal(joinB1.disposition, undefined);
  assert.equal(stateB.views[vkB].entries.find(e => e.localId === 's-pos1')?.persistedMessageId, 'session-user-o20');
  const joinB2 = recordSteerEnqueued(stateB, {viewKey: vkB, attemptId: 1, localId: 's-pos2', sequence: 3});
  stateB = joinB2.state;
  assert.equal(joinB2.disposition, undefined);
  assert.equal(stateB.views[vkB].entries.find(e => e.localId === 's-pos2')?.provenPersisted, true);

  // Case C: Identity-only buffered marker at frontier 1 followed by positive enrichment at frontier 5.
  const vkC = 'root:r2-c';
  let stateC = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: vkC,
    attemptId: 1,
    turnId: 'turn-r2c',
  });
  stateC = enqueuePendingSteerInput(stateC, {
    viewKey: vkC,
    attemptId: 1,
    localId: 's-id-only',
    clientMessageId: 'tok-id-only',
    message: makeUserMsg('s-id-only', 'enrich later'),
  });
  // Identity-only frame (sequence only, no has_message) at frontier 1 must NOT anchor evidenceFrontier=1!
  stateC = applySteerMarker(stateC, {
    viewKey: vkC,
    attemptId: 1,
    frontier: 1,
    event: {turn_id: 'turn-r2c', sequence: 4},
  }).state;
  assert.equal(stateC.views[vkC].bufferedMarkersBySequence[4]?.evidenceFrontier, undefined);
  // Positive enrichment arrives later at frontier 5.
  stateC = applySteerMarker(stateC, {
    viewKey: vkC,
    attemptId: 1,
    frontier: 5,
    event: {turn_id: 'turn-r2c', sequence: 4, has_message: false},
  }).state;
  assert.equal(stateC.views[vkC].bufferedMarkersBySequence[4]?.evidenceFrontier, 5);
  stateC = recordSteerEnqueued(stateC, {
    viewKey: vkC,
    attemptId: 1,
    localId: 's-id-only',
    sequence: 4,
  }).state;

  // Snapshot captured at frontier 4 (between identity-only 1 and positive 5) MUST NOT retire absent row!
  const prePosSnap = reconcilePendingInputs(stateC, {
    viewKey: vkC,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 4,
    attemptId: 1,
  });
  assert.equal(prePosSnap.remainingCount, 1);

  // Snapshot captured at frontier 5 retires the saved overlay exactly once.
  const postPosSnap = reconcilePendingInputs(prePosSnap.state, {
    viewKey: vkC,
    canonicalMessages: [],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 5,
    attemptId: 1,
  });
  assert.deepEqual(postPosSnap.retiredLocalIds, ['s-id-only']);
  assert.equal(postPosSnap.remainingCount, 0);
});

test('S14-R3: bookkeeping stays bounded by outstanding work, preserves multi-outstanding late 202, and clears on completion', () => {
  const viewKey = 'root:r3';
  let state = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 1,
    turnId: 'turn-r3',
  });

  // 1. 60 sequential dropped/failed steer actions leave zero accumulated IDs or retired tombstones.
  for (let i = 1; i <= 60; i += 1) {
    const localId = `seq-fail-${i}`;
    state = enqueuePendingSteerInput(state, {
      viewKey,
      attemptId: 1,
      localId,
      clientMessageId: `cid-fail-${i}`,
      message: makeUserMsg(localId, `fail ${i}`),
    });
    if (i % 2 === 0) {
      state = applySteerDroppedMarker(state, {
        viewKey,
        attemptId: 1,
        event: {turn_id: 'turn-r3', messages: [{client_message_id: `cid-fail-${i}`, write_failed: false}]},
      }).state;
    } else {
      state = failPendingInputRequest(state, {
        viewKey,
        attemptId: 1,
        localId,
        reason: 'network',
      }).state;
    }
  }
  assert.equal(state.views[viewKey].entries.length, 0);
  assert.equal('retiredDroppedLocalIds' in state.views[viewKey], false);
  assert.equal(Object.keys(state.views[viewKey].bufferedMarkersBySequence).length, 0);
  assert.equal(Object.keys(state.views[viewKey].droppedBySequence).length, 0);

  // 2. Fixed unknown-sequence overlay (K=1) + 50 unrelated sequence markers & drops -> bounded strictly by 2*K = 2.
  state = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's-fixed',
    clientMessageId: 'cid-fixed',
    message: makeUserMsg('s-fixed', 'waiting'),
  });
  for (let seq = 10; seq < 60; seq += 1) {
    state = applySteerMarker(state, {
      viewKey,
      attemptId: 1,
      frontier: seq,
      event: {turn_id: 'turn-r3', sequence: seq, has_message: true, message_id: `m-${seq}`},
    }).state;
    state = applySteerDroppedMarker(state, {
      viewKey,
      attemptId: 1,
      event: {turn_id: 'turn-r3', messages: [{sequence: seq + 1000, write_failed: false}]},
    }).state;
  }
  assert.ok(Object.keys(state.views[viewKey].bufferedMarkersBySequence).length <= 2);
  assert.ok(Object.keys(state.views[viewKey].droppedBySequence).length <= 2);

  // When s-fixed receives its sequence (or reconciles), all candidate buffers clear immediately.
  state = recordSteerEnqueued(state, {
    viewKey,
    attemptId: 1,
    localId: 's-fixed',
    sequence: 9999,
  }).state;
  assert.equal(Object.keys(state.views[viewKey].bufferedMarkersBySequence).length, 0);
  assert.equal(Object.keys(state.views[viewKey].droppedBySequence).length, 0);

  // 3. Multiple ordinary concurrent unknown-sequence late-202 requests (K=3) preserve all candidates and clear on reconcile.
  let multiState = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:r3-multi',
    attemptId: 1,
    turnId: 'turn-multi',
  });
  multiState = enqueuePendingSteerInput(multiState, {
    viewKey: 'root:r3-multi',
    attemptId: 1,
    localId: 'm1',
    message: makeUserMsg('m1', 'm1'),
  });
  multiState = enqueuePendingSteerInput(multiState, {
    viewKey: 'root:r3-multi',
    attemptId: 1,
    localId: 'm2',
    message: makeUserMsg('m2', 'm2'),
  });
  multiState = enqueuePendingSteerInput(multiState, {
    viewKey: 'root:r3-multi',
    attemptId: 1,
    localId: 'm3',
    message: makeUserMsg('m3', 'm3'),
  });
  multiState = applySteerMarker(multiState, {
    viewKey: 'root:r3-multi',
    attemptId: 1,
    frontier: 1,
    event: {turn_id: 'turn-multi', sequence: 1, has_message: true, message_id: 'row-1'},
  }).state;
  multiState = applySteerMarker(multiState, {
    viewKey: 'root:r3-multi',
    attemptId: 1,
    frontier: 2,
    event: {turn_id: 'turn-multi', sequence: 2, has_message: true, message_id: 'row-2'},
  }).state;
  multiState = applySteerMarker(multiState, {
    viewKey: 'root:r3-multi',
    attemptId: 1,
    frontier: 3,
    event: {turn_id: 'turn-multi', sequence: 3, has_message: true, message_id: 'row-3'},
  }).state;
  multiState = recordSteerEnqueued(multiState, {viewKey: 'root:r3-multi', attemptId: 1, localId: 'm1', sequence: 1}).state;
  multiState = recordSteerEnqueued(multiState, {viewKey: 'root:r3-multi', attemptId: 1, localId: 'm2', sequence: 2}).state;
  multiState = recordSteerEnqueued(multiState, {viewKey: 'root:r3-multi', attemptId: 1, localId: 'm3', sequence: 3}).state;
  assert.equal(Object.keys(multiState.views['root:r3-multi'].bufferedMarkersBySequence).length, 0);
  const doneMulti = reconcilePendingInputs(multiState, {
    viewKey: 'root:r3-multi',
    canonicalMessages: [
      makeUserMsg('row-1', 'm1'),
      makeUserMsg('row-2', 'm2'),
      makeUserMsg('row-3', 'm3'),
    ],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 3,
    attemptId: 1,
  });
  assert.deepEqual(doneMulti.retiredLocalIds, ['m1', 'm2', 'm3']);
  assert.equal(doneMulti.remainingCount, 0);
});

test('S14-R4: owner-turn binding, profile/attempt isolation, order-independent exact-ID reservation, and 1-to-many / many-to-1 ambiguity', () => {
  // 1. Same token in old turn / missing turnId CANNOT retire unbound attempt before explicit binding.
  const viewKey = 'root:r4';
  let unbound = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey,
    attemptId: 1,
  });
  unbound = enqueuePendingInitiatingInput(unbound, {
    viewKey,
    attemptId: 1,
    localId: 'init-new',
    clientMessageId: 'shared-cid',
    message: makeUserMsg('init-new', 'new turn input'),
  });
  const oldRowSnap = [
    makeUserMsg('session-user-old', 'old turn input', {
      ui: {turnId: 'turn-old', clientMessageId: 'shared-cid', kind: 'user'},
    }),
    makeUserMsg('session-user-corrupt', 'no turn row', {
      ui: {clientMessageId: 'shared-cid', kind: 'user'},
    }),
  ];
  const beforeBind = reconcilePendingInputs(unbound, {
    viewKey,
    canonicalMessages: oldRowSnap,
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 0,
    attemptId: 1,
  });
  assert.equal(beforeBind.retiredLocalIds.length, 0);
  assert.equal(beforeBind.remainingCount, 1);

  // After explicit bindPendingRunTurnId('turn-new'), 'turn-old' still does not match; only 'turn-new' matches.
  let bound = bindPendingRunTurnId(beforeBind.state, viewKey, 1, 'turn-new');
  const afterBindOldOnly = reconcilePendingInputs(bound, {
    viewKey,
    canonicalMessages: [oldRowSnap[0]],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 0,
    attemptId: 1,
  });
  assert.equal(afterBindOldOnly.retiredLocalIds.length, 0);

  const afterBindNew = reconcilePendingInputs(bound, {
    viewKey,
    canonicalMessages: [
      oldRowSnap[0],
      makeUserMsg('session-user-new', 'new turn input', {
        ui: {turnId: 'turn-new', clientMessageId: 'shared-cid', kind: 'user'},
      }),
    ],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 0,
    attemptId: 1,
  });
  assert.deepEqual(afterBindNew.retiredLocalIds, ['init-new']);
  assert.equal(afterBindNew.remainingCount, 0);

  // 2. Separate view/profile and attempt isolation.
  let isolated = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:r4#profile:fast',
    attemptId: 1,
    turnId: 'turn-fast',
  });
  isolated = enqueuePendingSteerInput(isolated, {
    viewKey: 'root:r4#profile:fast',
    attemptId: 1,
    localId: 'fast-1',
    clientMessageId: 'cid-fast',
    message: makeUserMsg('fast-1', 'fast'),
  });
  const wrongViewRec = reconcilePendingInputs(isolated, {
    viewKey: 'root:r4#profile:slow',
    canonicalMessages: [
      makeUserMsg('session-user-1', 'fast', {
        ui: {turnId: 'turn-fast', clientMessageId: 'cid-fast', kind: 'steer'},
      }),
    ],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 1,
    attemptId: 1,
  });
  assert.equal(wrongViewRec.remainingCount, 0);
  assert.equal(isolated.views['root:r4#profile:fast'].entries.length, 1);

  const wrongAttemptRec = reconcilePendingInputs(isolated, {
    viewKey: 'root:r4#profile:fast',
    canonicalMessages: [
      makeUserMsg('session-user-1', 'fast', {
        ui: {turnId: 'turn-fast', clientMessageId: 'cid-fast', kind: 'steer'},
      }),
    ],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 1,
    attemptId: 2,
  });
  assert.equal(wrongAttemptRec.retiredLocalIds.length, 0);
  assert.equal(wrongAttemptRec.remainingCount, 1);

  // 3. Mixed exact-ID / token competition with missing/corrupt UI in BOTH pending-entry orders!
  for (const order of ['exact-first', 'token-first']) {
    let comp = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
      viewKey: `root:comp-${order}`,
      attemptId: 1,
      turnId: 'turn-comp',
    });
    const addExact = () => {
      comp = enqueuePendingInitiatingInput(comp, {
        viewKey: `root:comp-${order}`,
        attemptId: 1,
        localId: 'e-exact',
        clientMessageId: 'cid-exact',
        message: makeUserMsg('e-exact', 'same text'),
      });
      comp = applyInputAcceptedMarker(comp, {
        viewKey: `root:comp-${order}`,
        attemptId: 1,
        frontier: 1,
        event: {turn_id: 'turn-comp', has_message: true, message_id: 'session-user-o1'},
      }).state;
    };
    const addToken = () => {
      comp = enqueuePendingSteerInput(comp, {
        viewKey: `root:comp-${order}`,
        attemptId: 1,
        localId: 'e-token',
        clientMessageId: 'cid-stolen-risk',
        message: makeUserMsg('e-token', 'same text'),
      });
    };
    if (order === 'exact-first') {
      addExact();
      addToken();
    } else {
      addToken();
      addExact();
    }

    // One canonical row whose ID belongs to e-exact, while corrupt UI (no turnId) has e-token's cid!
    const compRes = reconcilePendingInputs(comp, {
      viewKey: `root:comp-${order}`,
      canonicalMessages: [
        makeUserMsg('session-user-o1', 'same text', {
          ui: {clientMessageId: 'cid-stolen-risk'},
        }),
      ],
      isApplicableFullSnapshot: true,
      snapshotCapturedFrontier: 1,
      attemptId: 1,
    });
    assert.deepEqual(compRes.retiredLocalIds, ['e-exact']);
    assert.equal(compRes.remainingCount, 1);
    assert.equal(compRes.messages.some(m => m.id === 'e-token'), true);
  }

  // 4. 1-to-many canonical matches remain unresolved (exact-ID and token).
  let oneToMany = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:1m',
    attemptId: 1,
    turnId: 'turn-1m',
  });
  oneToMany = enqueuePendingSteerInput(oneToMany, {
    viewKey: 'root:1m',
    attemptId: 1,
    localId: 's-1m-tok',
    clientMessageId: 'dup-row-cid',
    message: makeUserMsg('s-1m-tok', 'dup'),
  });
  const res1m = reconcilePendingInputs(oneToMany, {
    viewKey: 'root:1m',
    canonicalMessages: [
      makeUserMsg('o1', 'dup', {ui: {turnId: 'turn-1m', clientMessageId: 'dup-row-cid', kind: 'steer'}}),
      makeUserMsg('o2', 'dup', {ui: {turnId: 'turn-1m', clientMessageId: 'dup-row-cid', kind: 'steer'}}),
    ],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 0,
    attemptId: 1,
  });
  assert.equal(res1m.retiredLocalIds.length, 0);
  assert.equal(res1m.remainingCount, 1);

  // 1-to-many exact-ID and many-to-1 token remain unresolved.
  let exact1m = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:1m-exact',
    attemptId: 1,
    turnId: 'turn-1m-exact',
  });
  exact1m = enqueuePendingInitiatingInput(exact1m, {
    viewKey: 'root:1m-exact',
    attemptId: 1,
    localId: 'init-1m',
    message: makeUserMsg('init-1m', 'dup'),
  });
  exact1m = applyInputAcceptedMarker(exact1m, {
    viewKey: 'root:1m-exact',
    attemptId: 1,
    frontier: 2,
    event: {turn_id: 'turn-1m-exact', has_message: true, message_id: 'dup-id'},
  }).state;
  const resExact1m = reconcilePendingInputs(exact1m, {
    viewKey: 'root:1m-exact',
    canonicalMessages: [makeUserMsg('dup-id', 'dup'), makeUserMsg('dup-id', 'dup')],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 1,
    attemptId: 1,
  });
  assert.equal(resExact1m.retiredLocalIds.length, 0);
  assert.equal(resExact1m.remainingCount, 1);

  let manyTo1 = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:m1',
    attemptId: 1,
    turnId: 'turn-m1',
  });
  manyTo1 = enqueuePendingSteerInput(manyTo1, {
    viewKey: 'root:m1',
    attemptId: 1,
    localId: 'm-a',
    clientMessageId: 'same-cid',
    message: makeUserMsg('m-a', 'a'),
  });
  manyTo1 = enqueuePendingSteerInput(manyTo1, {
    viewKey: 'root:m1',
    attemptId: 1,
    localId: 'm-b',
    clientMessageId: 'same-cid',
    message: makeUserMsg('m-b', 'b'),
  });
  const resM1 = reconcilePendingInputs(manyTo1, {
    viewKey: 'root:m1',
    canonicalMessages: [
      makeUserMsg('row-m1', 'a', {ui: {turnId: 'turn-m1', clientMessageId: 'same-cid', kind: 'steer'}}),
    ],
    isApplicableFullSnapshot: true,
    snapshotCapturedFrontier: 0,
    attemptId: 1,
  });
  assert.equal(resM1.retiredLocalIds.length, 0);
  assert.equal(resM1.remainingCount, 2);

  // Clearing view when unknown-sequence candidates exist removes all bookkeeping cleanly.
  let clearable = beginPendingRunAttempt(EMPTY_PENDING_RUN_INPUTS_STATE, {
    viewKey: 'root:clear',
    attemptId: 1,
    turnId: 'turn-clear',
  });
  clearable = enqueuePendingSteerInput(clearable, {
    viewKey: 'root:clear',
    attemptId: 1,
    localId: 'c1',
    message: makeUserMsg('c1', 'c1'),
  });
  clearable = applySteerMarker(clearable, {
    viewKey: 'root:clear',
    attemptId: 1,
    frontier: 1,
    event: {turn_id: 'turn-clear', sequence: 1, has_message: true, message_id: 'mc1'},
  }).state;
  assert.equal(Object.keys(clearable.views['root:clear'].bufferedMarkersBySequence).length, 1);
  clearable = clearPendingInputsForView(clearable, 'root:clear');
  assert.equal(clearable.views['root:clear'], undefined);
});
