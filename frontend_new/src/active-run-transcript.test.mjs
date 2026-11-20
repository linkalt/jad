import assert from 'node:assert/strict';
import test from 'node:test';

import {
  canHandoffLiveAssistantToCanonical,
  filterAttachedRunAssistantRows,
  isLiveAssistantMessageCovered,
  suppressAttachedRunTranscriptTail,
} from './active-run-transcript.ts';

test('legacy two-argument suppressAttachedRunTranscriptTail conservatively preserves all rows without last-user slicing', () => {
  const messages = [
    {id: 'prior-user', sender: 'user'},
    {id: 'prior-assistant', sender: 'assistant'},
    {id: 'active-user', sender: 'user'},
    {id: 'completed-provider-step', sender: 'assistant', steps: [{id: 'step-1'}]},
  ];

  // Without explicit identity/live evidence, a bare boolean cannot hide any assistant rows.
  assert.equal(suppressAttachedRunTranscriptTail(messages, true), messages);
  assert.equal(suppressAttachedRunTranscriptTail(messages, false), messages);
});

test('early attach before active user row lands preserves previous turn assistant rows (fails old last-user slicing)', () => {
  const messages = [
    {id: 'prior-user', sender: 'user', ui: {turnId: 'turn-prev'}},
    {
      id: 'prior-assistant',
      sender: 'assistant',
      ui: {turnId: 'turn-prev'},
      responseIds: ['resp-prev'],
    },
  ];

  // Even after a live snapshot arrives for turn-active, prior-assistant must remain visible.
  const liveMessage = {
    id: 'turn-active',
    sender: 'assistant',
    status: 'streaming',
    ui: {turnId: 'turn-active'},
    responseIds: ['resp-active-1'],
  };

  assert.equal(
    suppressAttachedRunTranscriptTail(messages, true, {
      ownedTurnId: 'turn-active',
      liveMessage,
    }),
    messages,
  );
  // And before liveMessage exists (merely attaching), nothing is suppressed.
  assert.equal(
    filterAttachedRunAssistantRows(messages, {
      hasLiveAttachedRun: true,
      ownedTurnId: 'turn-active',
      liveMessage: null,
    }),
    messages,
  );
});

test('suppresses only exact matching active assistant rows while preserving users, system rows, prior assistants, and steer-split order', () => {
  const messages = [
    {id: 'sys-1', sender: 'system'},
    {id: 'u-prev', sender: 'user', ui: {turnId: 'turn-prev'}},
    {
      id: 'a-prev',
      sender: 'assistant',
      ui: {turnId: 'turn-prev'},
      responseIds: ['resp-prev'],
    },
    {id: 'u-curr', sender: 'user', ui: {turnId: 'turn-curr'}},
    // Matched by ui.turnId:
    {id: 'a-curr-1', sender: 'assistant', ui: {turnId: 'turn-curr'}},
    // User steer row in the middle must stay visible:
    {id: 'u-steer', sender: 'user', ui: {turnId: 'turn-curr', kind: 'steer'}},
    // Matched by complete responseIds even with missing/corrupt UI metadata:
    {
      id: 'a-curr-2',
      sender: 'assistant',
      ui: {turnId: 123},
      responseIds: ['resp-curr-2'],
    },
    // Partial overlap (has resp-curr-2 AND resp-other) without matching turnId must NOT be suppressed:
    {
      id: 'a-partial',
      sender: 'assistant',
      responseIds: ['resp-curr-2', 'resp-other'],
    },
  ];

  const liveMessage = {
    id: 'turn-curr',
    sender: 'assistant',
    status: 'streaming',
    ui: {turnId: 'turn-curr'},
    responseIds: ['resp-curr-1', 'resp-curr-2'],
  };

  const filtered = filterAttachedRunAssistantRows(messages, {
    hasLiveAttachedRun: true,
    ownedTurnId: 'turn-curr',
    liveMessage,
  });

  assert.deepEqual(
    filtered.map(m => m.id),
    ['sys-1', 'u-prev', 'a-prev', 'u-curr', 'u-steer', 'a-partial'],
  );
});

test('no-ID old-server fallback preserves unmatched rows rather than guessing', () => {
  const messages = [
    {id: 'u-1', sender: 'user'},
    {id: 'a-1', sender: 'assistant'},
  ];
  const liveNoIds = {
    id: 'turn-1',
    sender: 'assistant',
    status: 'streaming',
  };

  assert.equal(
    filterAttachedRunAssistantRows(messages, {
      hasLiveAttachedRun: true,
      liveMessage: liveNoIds,
    }),
    messages,
  );
});

test('whole-live coverage uses unsuppressed canonical rows, enforces settled/no-unrepresented-content, and rejects partial/bad/duplicate IDs', () => {
  const unsuppressed = [
    {id: 'u-1', sender: 'user', ui: {turnId: 'turn-1'}},
    {
      id: 'a-1',
      sender: 'assistant',
      ui: {turnId: 'turn-1'},
      responseIds: ['resp-1'],
    },
    {id: 'u-steer', sender: 'user', ui: {turnId: 'turn-1', kind: 'steer'}},
    {
      id: 'a-2',
      sender: 'assistant',
      // Corrupt/disabled UI metadata does not block metadata-free responseIds proof:
      ui: null,
      responseIds: ['resp-2', 'resp-3'],
    },
  ];

  const liveComplete = {
    id: 'turn-1',
    sender: 'assistant',
    status: 'complete',
    ui: {turnId: 'turn-1'},
    responseIds: ['resp-1', 'resp-2', 'resp-3'],
  };

  // Filtered list hides a-1 and a-2, so passing the filtered list CANNOT prove coverage!
  const filtered = filterAttachedRunAssistantRows(unsuppressed, {
    hasLiveAttachedRun: true,
    ownedTurnId: 'turn-1',
    liveMessage: liveComplete,
  });
  assert.deepEqual(
    filtered.map(m => m.id),
    ['u-1', 'u-steer'],
  );
  assert.equal(
    isLiveAssistantMessageCovered(filtered, liveComplete, {
      isLiveSettled: true,
      ownedTurnId: 'turn-1',
    }),
    false,
  );

  // Unsuppressed rows prove full multi-row + aggregated-tool coverage when settled:
  assert.equal(
    isLiveAssistantMessageCovered(unsuppressed, liveComplete, {
      isLiveSettled: true,
      ownedTurnId: 'turn-1',
    }),
    true,
  );

  // Missing settled precondition or unrepresented active content or streaming status returns false:
  assert.equal(isLiveAssistantMessageCovered(unsuppressed, liveComplete), false);
  assert.equal(
    isLiveAssistantMessageCovered(unsuppressed, liveComplete, {
      isLiveSettled: true,
      hasUnrepresentedActiveContent: true,
    }),
    false,
  );
  assert.equal(
    isLiveAssistantMessageCovered(
      unsuppressed,
      {...liveComplete, status: 'streaming'},
      {isLiveSettled: true},
    ),
    false,
  );

  // Empty-first step (live only has visible resp-2) covered by single persisted row with resp-2:
  assert.equal(
    isLiveAssistantMessageCovered(
      [{id: 'a-vis', sender: 'assistant', responseIds: ['resp-2']}],
      {id: 'turn-empty-first', sender: 'assistant', status: 'complete', responseIds: ['resp-2']},
      {isLiveSettled: true},
    ),
    true,
  );

  // Partial overlap or turnId-only / row-ID-only match never proves whole-live coverage:
  assert.equal(
    isLiveAssistantMessageCovered(
      [{id: 'turn-1', sender: 'assistant', ui: {turnId: 'turn-1'}, responseIds: ['resp-1']}],
      liveComplete,
      {isLiveSettled: true, ownedTurnId: 'turn-1'},
    ),
    false,
  );
  assert.equal(
    isLiveAssistantMessageCovered(
      [{id: 'turn-1', sender: 'assistant', ui: {turnId: 'turn-1'}}],
      {id: 'turn-1', sender: 'assistant', status: 'complete', ui: {turnId: 'turn-1'}},
      {isLiveSettled: true, ownedTurnId: 'turn-1'},
    ),
    false,
  );

  // Missing, empty, malformed, or duplicate responseIds are unavailable (never vacuously covered):
  for (const badIds of [undefined, [], [''], ['resp-1', 'resp-1'], [123]]) {
    assert.equal(
      isLiveAssistantMessageCovered(
        unsuppressed,
        {...liveComplete, responseIds: badIds},
        {isLiveSettled: true},
      ),
      false,
    );
    assert.equal(
      isLiveAssistantMessageCovered(
        [{id: 'a-bad', sender: 'assistant', responseIds: badIds}],
        {...liveComplete, responseIds: ['resp-1']},
        {isLiveSettled: true},
      ),
      false,
    );
  }
});

test('terminal canonical handoff gate authorizes old-server completed handoff while retaining failed/uncommitted partial content', () => {
  assert.deepEqual(
    canHandoffLiveAssistantToCanonical({
      postTerminalSnapshotApplied: true,
      outcome: 'completed',
      hasUncommittedPartialContent: false,
      coveredByCanonical: false,
    }),
    {
      shouldRetireLiveMessage: true,
      retainLivePartial: false,
      reason: 'post_terminal_canonical_barrier',
    },
  );

  assert.deepEqual(
    canHandoffLiveAssistantToCanonical({
      postTerminalSnapshotApplied: true,
      outcome: 'failed',
      hasUncommittedPartialContent: true,
      coveredByCanonical: false,
    }),
    {
      shouldRetireLiveMessage: false,
      retainLivePartial: true,
      reason: 'uncommitted_partial_retained',
    },
  );

  // Whole-live coverage is content proof: the pessimistic partial flag does not veto it (Step 17).
  for (const outcome of ['failed', 'aborted', 'disconnected', 'unknown']) {
    for (const postTerminalSnapshotApplied of [false, true]) {
      assert.deepEqual(
        canHandoffLiveAssistantToCanonical({
          postTerminalSnapshotApplied,
          outcome,
          hasUncommittedPartialContent: true,
          coveredByCanonical: true,
        }),
        {
          shouldRetireLiveMessage: true,
          retainLivePartial: false,
          reason: 'canonical_response_coverage',
        },
      );
    }
  }

  // A failed run is a completed turn: with nothing uncommitted it hands off at the post-terminal barrier,
  // and still waits for that barrier before then.
  assert.deepEqual(
    canHandoffLiveAssistantToCanonical({
      postTerminalSnapshotApplied: true,
      outcome: 'failed',
      hasUncommittedPartialContent: false,
      coveredByCanonical: false,
    }),
    {
      shouldRetireLiveMessage: true,
      retainLivePartial: false,
      reason: 'post_terminal_canonical_barrier',
    },
  );
  assert.deepEqual(
    canHandoffLiveAssistantToCanonical({
      postTerminalSnapshotApplied: false,
      outcome: 'failed',
      hasUncommittedPartialContent: false,
      coveredByCanonical: false,
    }),
    {
      shouldRetireLiveMessage: false,
      retainLivePartial: false,
      reason: 'awaiting_proof_or_barrier',
    },
  );

  for (const outcome of ['aborted', 'disconnected']) {
    assert.deepEqual(
      canHandoffLiveAssistantToCanonical({
        postTerminalSnapshotApplied: true,
        outcome,
        hasUncommittedPartialContent: false,
        coveredByCanonical: false,
      }),
      {
        shouldRetireLiveMessage: false,
        retainLivePartial: true,
        reason: 'awaiting_proof_or_barrier',
      },
    );
  }
});
