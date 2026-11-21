import assert from 'node:assert/strict';
import test from 'node:test';

import {
  WAIT_RELEASE_MAX_MESSAGE_BYTES,
  applyWaitControlsToBoxState,
  closeWaitBoxState,
  completeWaitReleaseInBoxState,
  completeWaitSteerInBoxState,
  createWaitReleaseRequestId,
  extractAsyncCallMessages,
  failWaitReleaseInBoxState,
  formatWaitCountdown,
  openWaitBoxForCall,
  parseAsyncWaitReleaseRecord,
  seedWaitThreadFromCall,
  resolveActiveWaitForBox,
  resolveAsyncCallMessages,
  settleWaitBoxOnRunEnd,
  validateWaitReleaseMessage,
} from './wait-controls.ts';

test('extractAsyncCallMessages parses only finalized async(action="wait") calls', () => {
  assert.equal(
    extractAsyncCallMessages({
      name: 'async',
      partial: false,
      arguments: JSON.stringify({action: 'wait', wait_ms: 60000, messages: '  Working on step 2  '}),
    }),
    'Working on step 2',
  );
  // Never parse partial streaming arguments.
  assert.equal(
    extractAsyncCallMessages({
      name: 'async',
      partial: true,
      arguments: JSON.stringify({action: 'wait', messages: 'half streamed'}),
    }),
    undefined,
  );
  // Other async actions and other tools are ignored.
  assert.equal(
    extractAsyncCallMessages({
      name: 'async',
      partial: false,
      arguments: JSON.stringify({action: 'status', messages: 'ignored'}),
    }),
    undefined,
  );
  assert.equal(
    extractAsyncCallMessages({
      name: 'exec',
      partial: false,
      arguments: JSON.stringify({action: 'wait', messages: 'ignored'}),
    }),
    undefined,
  );
  // Whitespace-only or malformed JSON returns undefined.
  assert.equal(
    extractAsyncCallMessages({
      name: 'async',
      partial: false,
      arguments: JSON.stringify({action: 'wait', messages: '   \n '}),
    }),
    undefined,
  );
  assert.equal(
    extractAsyncCallMessages({
      name: 'async',
      partial: false,
      arguments: '{not-json',
    }),
    undefined,
  );
});

test('resolveAsyncCallMessages prefers live wait_controls state and falls back to finalized args', () => {
  const call = {
    name: 'async',
    callId: 'c1',
    partial: false,
    arguments: JSON.stringify({action: 'wait', messages: 'From args'}),
  };
  const live = {
    turn_id: 't1',
    seq: 2,
    active: [{
      wait_id: 'w1',
      call_id: 'c1',
      effective_wait_ms: 60000,
      started_at: '2026-01-01T00:00:00Z',
      deadline_at: '2026-01-01T00:01:00Z',
      can_stop: true,
      messages: 'From active',
    }],
    call_messages: {c1: 'From call_messages'},
  };
  assert.equal(resolveAsyncCallMessages(call, live), 'From call_messages');
  assert.equal(resolveAsyncCallMessages(call, {...live, call_messages: undefined}), 'From active');
  assert.equal(resolveAsyncCallMessages(call, undefined), 'From args');
  // Partial call still uses server-published call_messages, never parses partial args.
  assert.equal(
    resolveAsyncCallMessages({...call, partial: true}, {turn_id: 't1', seq: 1, active: []}),
    undefined,
  );
});

test('parseAsyncWaitReleaseRecord reads the conversation an async wait wrote into its result', () => {
  // The shape the async tool renders when the user stopped a wait with a message.
  const result = [
    '{"id":"c-rel","status":"ok","summary":"User stopped this async wait and has a message for you: \\"How long left?\\""}',
    '',
    '--- INFORMATION ---',
    'action: wait',
    'signals: []',
    'pending: 1',
    'conversation: {"elapsed_ms":150,"message":"How long left?","reason":"user_released_wait","remaining_ms":9850}',
    'latest: [{"id":"live","kind":"fake","text":"progress line 1"}]',
    '',
  ].join('\n');
  assert.deepEqual(parseAsyncWaitReleaseRecord(result), {
    reason: 'user_released_wait',
    message: 'How long left?',
    elapsedMs: 150,
    remainingMs: 9850,
  });

  // A plain stop has nothing to say back: the record is still there, without a message.
  assert.deepEqual(
    parseAsyncWaitReleaseRecord(
      'x\nconversation: {"elapsed_ms":50,"message":"","reason":"user_released_wait","remaining_ms":9950}\n',
    ),
    {reason: 'user_released_wait', message: undefined, elapsedMs: 50, remainingMs: 9950},
  );

  // A wait that ended on its own wrote no record.
  assert.equal(parseAsyncWaitReleaseRecord('action: wait\npending: 0\nlater: []\n'), undefined);
  assert.equal(parseAsyncWaitReleaseRecord(''), undefined);
  // Truncated or malformed records are dropped whole, never half-read.
  assert.equal(
    parseAsyncWaitReleaseRecord('conversation: {"elapsed_ms":150,"message":"How long le'),
    undefined,
  );
  assert.equal(parseAsyncWaitReleaseRecord('conversation: ["not","an","object"]'), undefined);
  assert.equal(parseAsyncWaitReleaseRecord('conversation: {"message":"no reason"}'), undefined);
});

test('a finished async conversation reopens with the user message its result recorded', () => {
  const result = [
    '--- INFORMATION ---',
    JSON.stringify({elapsed_ms: 28557, message: "open browser and go to google.com search `omniroute` and go to it's github page", reason: 'user_released_wait', remaining_ms: 271442}).replace(/^/, 'conversation: '),
  ].join('\n');
  const release = parseAsyncWaitReleaseRecord(result);
  assert.equal(release?.reason, 'user_released_wait');

  // Opening a history call: no wait state left, only the call's own message and
  // the record of what the user said back.
  const opened = openWaitBoxForCall(
    undefined,
    'c1',
    undefined,
    'Searching and browsing while I keep using the handles',
    release,
  );
  assert.equal(opened.isOpen, true);
  assert.equal(opened.canMessage, false);
  assert.deepEqual(opened.thread.map(entry => [entry.role, entry.text]), [
    ['agent', 'Searching and browsing while I keep using the handles'],
    ['user', "open browser and go to google.com search `omniroute` and go to it's github page"],
  ]);

  // Reopening the same conversation keeps the thread it already has, once.
  const reopened = openWaitBoxForCall(opened, 'c1', undefined, undefined, release);
  assert.equal(reopened.thread.length, 2);

  // Clicking a second finished wait in history switches to that wait's own
  // conversation instead of keeping the first one's thread.
  const secondRelease = parseAsyncWaitReleaseRecord(
    'conversation: {"elapsed_ms":100,"message":"check status","reason":"user_released_wait","remaining_ms":900}\n',
  );
  const second = openWaitBoxForCall(reopened, 'c2', undefined, 'Running build', secondRelease);
  assert.equal(second.callId, 'c2');
  assert.deepEqual(second.thread.map(entry => [entry.role, entry.text]), [
    ['agent', 'Running build'],
    ['user', 'check status'],
  ]);

  // Only the user's message when the call carried none.
  assert.deepEqual(
    seedWaitThreadFromCall('c2', undefined, {...release, message: 'Status?'}).map(entry => entry.role),
    ['user'],
  );
  // Nothing to seed from a release without a message, or from no release at all.
  assert.deepEqual(seedWaitThreadFromCall('c3', 'Agent text', {...release, message: undefined}), []);
  assert.deepEqual(seedWaitThreadFromCall('c3', 'Agent text', undefined), []);
});

test('applyWaitControlsToBoxState auto-opens once per latest_reply.seq and preserves drafts', () => {
  const initialState = {
    turn_id: 't1',
    seq: 1,
    active: [{
      wait_id: 'w1',
      call_id: 'c1',
      effective_wait_ms: 60000,
      started_at: '2026-01-01T00:00:00Z',
      deadline_at: '2026-01-01T00:01:00Z',
      can_stop: true,
    }],
  };
  // Without latest_reply and no existing box, stay closed (undefined).
  assert.equal(applyWaitControlsToBoxState(undefined, initialState), undefined);

  // Reply arrives after user release -> auto-opens.
  const replyState = {
    turn_id: 't1',
    seq: 2,
    active: [{
      wait_id: 'w2',
      call_id: 'c2',
      effective_wait_ms: 60000,
      started_at: '2026-01-01T00:00:05Z',
      deadline_at: '2026-01-01T00:01:05Z',
      can_stop: true,
      messages: 'About 30s left.',
    }],
    call_messages: {c2: 'About 30s left.'},
    latest_reply: {call_id: 'c2', messages: 'About 30s left.', seq: 1},
  };
  const opened = applyWaitControlsToBoxState(undefined, replyState);
  assert.equal(opened?.isOpen, true);
  assert.equal(opened?.callId, 'c2');
  assert.equal(opened?.waitId, 'w2');
  assert.equal(opened?.seenReplySeq, 1);
  assert.equal(opened?.thread.length, 1);
  assert.equal(opened?.thread[0]?.text, 'About 30s left.');

  // User closes the box and starts typing in another open or later wait; replaying seq 1 does not reopen.
  const closed = closeWaitBoxState(opened);
  assert.equal(closed?.isOpen, false);
  const afterReplay = applyWaitControlsToBoxState(closed, replyState);
  assert.equal(afterReplay?.isOpen, false);
  assert.equal(afterReplay?.thread.length, 1);

  // User has unsent draft when reply seq 2 arrives -> draft is preserved.
  const withDraft = {...closed, draft: 'unsent note'};
  const reopened = applyWaitControlsToBoxState(withDraft, {
    ...replyState,
    seq: 3,
    latest_reply: {call_id: 'c3', messages: 'Done soon.', seq: 2},
  });
  assert.equal(reopened?.isOpen, true);
  assert.equal(reopened?.draft, 'unsent note');
  assert.equal(reopened?.seenReplySeq, 2);
});

test('box lifecycle preserves draft on conflict/end and clears on successful release', () => {
  const waitControls = {
    turn_id: 't1',
    seq: 1,
    active: [
      {
        wait_id: 'w1',
        call_id: 'c1',
        effective_wait_ms: 60000,
        started_at: '2026-01-01T00:00:00Z',
        deadline_at: '2026-01-01T00:01:00Z',
        can_stop: true,
      },
      {
        wait_id: 'w2',
        call_id: 'c2',
        effective_wait_ms: 60000,
        started_at: '2026-01-01T00:00:00Z',
        deadline_at: '2026-01-01T00:01:00Z',
        can_stop: true,
      },
    ],
  };
  let box = openWaitBoxForCall(undefined, 'c1', waitControls);
  assert.equal(box.waitId, 'w1');
  assert.equal(resolveActiveWaitForBox(box, waitControls)?.wait_id, 'w1');

  // If w1 settles while w2 is still active, the box re-binds to w2 through the
  // state update, and then resolves it. A stale box never borrows a wait that
  // belongs to another call: the panel only stops what it is showing.
  const onlyW2 = {...waitControls, active: [waitControls.active[1]]};
  assert.equal(resolveActiveWaitForBox(box, onlyW2), undefined);
  const rebound = applyWaitControlsToBoxState(box, onlyW2);
  assert.equal(rebound?.waitId, 'w2');
  assert.equal(resolveActiveWaitForBox(rebound, onlyW2)?.wait_id, 'w2');

  // Opening the stop icon of a call whose wait is over shows that call's
  // conversation read-only, even while another call's wait is running.
  const openedCompleted = openWaitBoxForCall(undefined, 'c0', onlyW2, 'Earlier reply');
  assert.equal(openedCompleted.waitId, undefined);
  assert.equal(openedCompleted.canMessage, false);
  assert.equal(resolveActiveWaitForBox(openedCompleted, onlyW2), undefined);

  // Conflict error preserves draft and keeps box open.
  box = {...box, draft: 'Keep this text', isSubmitting: true};
  const failed = failWaitReleaseInBoxState(box, 'the async wait has already finished');
  assert.equal(failed?.isOpen, true);
  assert.equal(failed?.isSubmitting, false);
  assert.equal(failed?.draft, 'Keep this text');
  assert.equal(failed?.error, 'the async wait has already finished');

  // Run ending while open with draft keeps box open, preserves draft, and appends final reply if provided.
  const settled = settleWaitBoxOnRunEnd(failed, 'Final status update');
  assert.equal(settled?.isOpen, true);
  assert.equal(settled?.draft, 'Keep this text');
  assert.equal(settled?.waitId, undefined);
  assert.equal(settled?.thread.at(-1)?.role, 'agent');
  assert.equal(settled?.thread.at(-1)?.text, 'Final status update');

  // Sending a non-empty wait release keeps the box open for multi-turn continuity.
  const completedWithMsg = completeWaitReleaseInBoxState(box, 'w1', 'req-1', 'How long left?');
  assert.equal(completedWithMsg.isOpen, true);
  assert.equal(completedWithMsg.waitId, undefined);
  assert.equal(completedWithMsg.draft, '');
  assert.equal(completedWithMsg.thread.at(-1)?.role, 'user');
  assert.equal(completedWithMsg.thread.at(-1)?.text, 'How long left?');

  // Empty release ("Stop wait" without message) closes the box.
  const completedEmpty = completeWaitReleaseInBoxState(box, 'w1', 'req-2', undefined);
  assert.equal(completedEmpty.isOpen, false);
  assert.equal(completedEmpty.draft, '');
});

test('multi-turn continuity: release -> call_messages -> steer -> final reply without duplicates', () => {
  const turn1Wait = {
    wait_id: 'w1',
    call_id: 'c1',
    effective_wait_ms: 60000,
    started_at: '2026-01-01T00:00:00Z',
    deadline_at: '2026-01-01T00:01:00Z',
    can_stop: true,
  };
  let box = openWaitBoxForCall(undefined, 'c1', {turn_id: 't1', seq: 1, active: [turn1Wait]});
  box = completeWaitReleaseInBoxState({...box, draft: 'Turn 1 question'}, 'w1', 'r1', 'Turn 1 question');
  assert.equal(box.isOpen, true);
  assert.equal(box.thread.length, 1);

  // Agent replies in turn 2 via latest_reply and registers w2.
  box = applyWaitControlsToBoxState(box, {
    turn_id: 't1',
    seq: 2,
    active: [{...turn1Wait, wait_id: 'w2', call_id: 'c2', messages: 'Turn 2 answer'}],
    call_messages: {c2: 'Turn 2 answer'},
    latest_reply: {call_id: 'c2', messages: 'Turn 2 answer', seq: 1},
  });
  assert.equal(box?.isOpen, true);
  assert.equal(box?.waitId, 'w2');
  assert.equal(box?.thread.length, 2);
  assert.equal(box?.thread[1]?.text, 'Turn 2 answer');

  // While open, a follow-up call_messages update without latest_reply appends once and never duplicates.
  const updatedState = {
    turn_id: 't1',
    seq: 3,
    active: [],
    call_messages: {c2: 'Turn 2 answer', c3: 'Extra progress update'},
  };
  box = applyWaitControlsToBoxState(box, updatedState);
  assert.equal(box?.waitId, undefined);
  assert.equal(box?.thread.length, 3);
  assert.equal(box?.thread[2]?.text, 'Extra progress update');
  // Re-applying identical state does not duplicate.
  const sameBox = applyWaitControlsToBoxState(box, updatedState);
  assert.equal(sameBox, box);

  // Steer appends user message, clears stale waitId, and keeps box open.
  box = completeWaitSteerInBoxState({...box, waitId: 'w_stale'}, 'steer-1', 'Keep going');
  assert.equal(box.isOpen, true);
  assert.equal(box.waitId, undefined);
  assert.equal(box.thread.length, 4);
  assert.equal(box.thread[3]?.role, 'user');
  assert.equal(box.thread[3]?.text, 'Keep going');

  // Final run end appends final reply once, and repeating does not duplicate.
  const settled = settleWaitBoxOnRunEnd(box, 'All tasks done.');
  assert.equal(settled?.isOpen, true);
  assert.equal(settled?.thread.length, 5);
  assert.equal(settled?.thread[4]?.text, 'All tasks done.');
  const settledAgain = settleWaitBoxOnRunEnd(settled, 'All tasks done.');
  assert.equal(settledAgain?.thread.length, 5);
});

test('a box takes a message while its wait is stoppable or its run is steered, and not after either is over', () => {
  const running = {
    wait_id: 'w1',
    call_id: 'c1',
    effective_wait_ms: 60000,
    started_at: '2026-01-01T00:00:00Z',
    deadline_at: '2026-01-01T00:01:00Z',
    can_stop: true,
  };
  const state = {turn_id: 't1', seq: 1, active: [running], call_messages: {c1: 'Still working'}};

  // Opened from its own live wait: the message releases that wait.
  const live = openWaitBoxForCall(undefined, 'c1', state);
  assert.equal(live.canMessage, true);
  assert.equal(live.waitId, 'w1');

  // The user releases it: the turn continues, so the box can still steer it.
  const released = completeWaitReleaseInBoxState({...live, draft: 'How long?'}, 'w1', 'r1', 'How long?');
  assert.equal(released.canMessage, true);

  // The run moves on to other tool calls, then ends: reading the conversation
  // again finds its input off, however busy the turn was meanwhile.
  const settled = settleWaitBoxOnRunEnd(released, 'All done.');
  assert.equal(settled?.canMessage, false);
  const reopened = openWaitBoxForCall(settled, 'c1', {...state, active: []});
  assert.equal(reopened.canMessage, false);
  assert.equal(reopened.isOpen, true);
  assert.equal(reopened.thread.length, 2, 'the thread survives to be read');

  // A wait that cannot be stopped is not a way in either.
  const notStoppable = openWaitBoxForCall(undefined, 'c1', {
    ...state,
    active: [{...running, can_stop: false}],
  });
  assert.equal(notStoppable.canMessage, false);
  assert.equal(notStoppable.waitId, undefined);
});

test('request id, message byte-length validation, and countdown formatting', () => {
  const id1 = createWaitReleaseRequestId();
  const id2 = createWaitReleaseRequestId();
  assert.ok(id1.length > 0 && id2.length > 0 && id1 !== id2);

  assert.deepEqual(validateWaitReleaseMessage('   '), {ok: true, message: undefined});
  assert.deepEqual(validateWaitReleaseMessage('  hello  '), {ok: true, message: 'hello'});
  // Multi-byte UTF-8 boundary check (each emoji is 4 UTF-8 bytes).
  const maxFits = 'a'.repeat(WAIT_RELEASE_MAX_MESSAGE_BYTES);
  assert.deepEqual(validateWaitReleaseMessage(maxFits), {ok: true, message: maxFits});
  const overUtf8 = '🚀'.repeat(WAIT_RELEASE_MAX_MESSAGE_BYTES / 4) + 'a';
  const rejected = validateWaitReleaseMessage(overUtf8);
  assert.equal(rejected.ok, false);

  const deadline = '2026-01-01T00:02:05.000Z';
  const base = Date.parse('2026-01-01T00:00:00.000Z');
  assert.equal(formatWaitCountdown(deadline, base), '2m 5s left');
  assert.equal(formatWaitCountdown(deadline, Date.parse('2026-01-01T00:01:55.000Z')), '10s left');
  assert.equal(formatWaitCountdown(deadline, Date.parse('2026-01-01T00:02:05.000Z')), '0s left');
  assert.equal(formatWaitCountdown(deadline, Date.parse('2026-01-01T00:03:00.000Z')), '0s left');
  assert.equal(formatWaitCountdown('not-a-date', base), '');
});

test('non-async tools resolve server messages and seed the release thread, but never read their own arguments', () => {
  for (const name of ['exec', 'subagent', 'profile_message', 'tool_smith']) {
    const call = {
      name,
      callId: `c-${name}`,
      partial: false,
      arguments: JSON.stringify({action: 'wait', messages: 'tool argument, not a wait message'}),
    };
    assert.equal(extractAsyncCallMessages(call), undefined);
    assert.equal(resolveAsyncCallMessages(call, undefined), undefined);
    const live = {
      turn_id: 't1',
      seq: 1,
      active: [{
        wait_id: `w-${name}`,
        call_id: call.callId,
        effective_wait_ms: 60000,
        started_at: '2026-01-01T00:00:00Z',
        deadline_at: '2026-01-01T00:01:00Z',
        can_stop: true,
        messages: 'From active',
      }],
      call_messages: {[call.callId]: 'From call_messages'},
    };
    assert.equal(resolveAsyncCallMessages(call, live), 'From call_messages');
    assert.equal(resolveAsyncCallMessages(call, {...live, call_messages: undefined}), 'From active');
    const thread = seedWaitThreadFromCall(call.callId, undefined, {message: 'stop now'});
    assert.deepEqual(thread.map(entry => [entry.role, entry.text]), [['user', 'stop now']]);
  }
});
