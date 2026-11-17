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

  // Replaying an older steer_state or re-enqueuing s2 cannot resurrect dropped s2 or s4.
  const reEnqueueS2 = enqueuePendingSteerInput(state, {
    viewKey,
    attemptId: 1,
    localId: 's2',
    clientMessageId: 'tok-2',
    message: makeUserMsg('s2', 'unsaved suffix'),
  });
  assert.equal(reEnqueueS2.views[viewKey].entries.some(e => e.localId === 's2'), false);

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
