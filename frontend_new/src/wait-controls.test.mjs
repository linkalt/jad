import assert from 'node:assert/strict';
import test from 'node:test';

import {
  WAIT_RELEASE_MAX_MESSAGE_BYTES,
  applyWaitControlsToBoxState,
  closeWaitBoxState,
  completeWaitReleaseInBoxState,
  createWaitReleaseRequestId,
  extractAsyncCallMessages,
  failWaitReleaseInBoxState,
  formatWaitCountdown,
  openWaitBoxForCall,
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

  // If w1 settles while w2 is still active, resolveActiveWaitForBox does NOT hijack w2.
  const onlyW2 = {...waitControls, active: [waitControls.active[1]]};
  assert.equal(resolveActiveWaitForBox(box, onlyW2), undefined);

  // Opening via "you have messages" on a completed call while w2 is active allows replying to w2.
  const openedCompleted = openWaitBoxForCall(undefined, 'c0', onlyW2, 'Earlier reply');
  assert.equal(openedCompleted.waitId, 'w2');
  assert.equal(resolveActiveWaitForBox(openedCompleted, onlyW2)?.wait_id, 'w2');

  // Conflict error preserves draft and keeps box open.
  box = {...box, draft: 'Keep this text', isSubmitting: true};
  const failed = failWaitReleaseInBoxState(box, 'the async wait has already finished');
  assert.equal(failed?.isOpen, true);
  assert.equal(failed?.isSubmitting, false);
  assert.equal(failed?.draft, 'Keep this text');
  assert.equal(failed?.error, 'the async wait has already finished');

  // Run ending while open with draft keeps box open and preserves draft.
  const settled = settleWaitBoxOnRunEnd(failed);
  assert.equal(settled?.isOpen, true);
  assert.equal(settled?.draft, 'Keep this text');
  assert.equal(settled?.waitId, undefined);

  // Successful release clears draft, closes box, and records user message in thread.
  const completed = completeWaitReleaseInBoxState(box, 'w1', 'req-1', 'How long left?');
  assert.equal(completed.isOpen, false);
  assert.equal(completed.draft, '');
  assert.equal(completed.thread.at(-1)?.role, 'user');
  assert.equal(completed.thread.at(-1)?.text, 'How long left?');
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
