import type {WaitControlActive, WaitControlsState} from './api';
import type {WebUiToolCall} from './web-ui-part-groups';

export const WAIT_RELEASE_MAX_MESSAGE_BYTES = 8192;

export interface WaitConversationMessage {
  id: string;
  role: 'user' | 'agent';
  text: string;
  callId?: string;
  waitId?: string;
}

export interface WaitBoxViewState {
  isOpen: boolean;
  callId?: string;
  waitId?: string;
  selectedMessages?: string;
  draft: string;
  isSubmitting: boolean;
  error: string | null;
  seenReplySeq: number;
  thread: WaitConversationMessage[];
  /**
   * Whether this conversation can still take a message.
   *
   * A stoppable wait is released with one, and a run the user already messaged
   * is steered with one, so this is true while either is open to this box. It
   * is decided when the box opens, from that call's own wait: a conversation
   * the user clicks back into after its wait settled — the agent has moved on
   * to other tool calls — is there to be read, and its input stays off even
   * though the run that produced it is still going.
   */
  canMessage: boolean;
}

/**
 * What the async-messages panel needs to render, minus its own edge.
 *
 * `App` owns the box (thread, draft, submit state) and the endpoints; the pane
 * owns the panel's edge, its width and its close, so the two meet through this
 * value instead of through a drawer in the composer.
 */
export interface WaitPanelView {
  box: WaitBoxViewState;
  activeWait: WaitControlActive | undefined;
  /** The messages of the async call this box shows, live or finalized. */
  callMessages: string | undefined;
  onChangeDraft: (value: string) => void;
  onSubmitRelease: (waitId: string) => void;
  onSubmitSteer: () => void;
  /**
   * Bumped once per agent reply this box has taken in. The pane watches it, not
   * the box, so that an answer to an interrupted wait opens the panel by itself
   * — the user is waiting for that answer — while a click on the stop icon
   * never changes it.
   */
  attentionSeq: number;
}

export function extractAsyncCallMessages(
  call: Pick<WebUiToolCall, 'name' | 'arguments' | 'partial'>,
): string | undefined {
  if (call.name !== 'async' || call.partial === true) {
    return undefined;
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(call.arguments) as unknown;
  } catch {
    return undefined;
  }
  if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
    return undefined;
  }
  const record = parsed as Record<string, unknown>;
  if (record.action !== 'wait' || typeof record.messages !== 'string') {
    return undefined;
  }
  const trimmed = record.messages.trim();
  return trimmed.length > 0 ? trimmed : undefined;
}

export function findActiveWaitForCall(
  callId: string,
  waitControls?: WaitControlsState,
): WaitControlActive | undefined {
  return waitControls?.active.find(entry => entry.call_id === callId);
}

export function resolveAsyncCallMessages(
  call: Pick<WebUiToolCall, 'name' | 'callId' | 'arguments' | 'partial'>,
  waitControls?: WaitControlsState,
): string | undefined {
  const fromMap = waitControls?.call_messages?.[call.callId]?.trim();
  if (fromMap !== undefined && fromMap.length > 0) {
    return fromMap;
  }
  const fromActive = findActiveWaitForCall(call.callId, waitControls)?.messages?.trim();
  if (fromActive !== undefined && fromActive.length > 0) {
    return fromActive;
  }
  return extractAsyncCallMessages(call);
}

/** One `key: value` line of a tool result, as an object, when it is one. */
function recordOf(value: unknown): Record<string, unknown> | undefined {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return undefined;
  }
  return value as Record<string, unknown>;
}

function finiteNumber(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined;
}

/**
 * What an async wait's result records of a conversation the user ended.
 *
 * A wait the user stopped with a message writes that message into the result as
 * `conversation: {"reason":"user_released_wait","message":…}`, because the
 * message is the agent's input rather than a part of the transcript. A stored
 * session has no live `call_messages` left to replay, so this record — not the
 * transcript around the call — is where the panel finds what the user said.
 */
export interface AsyncWaitReleaseRecord {
  /** Why the wait ended: `user_released_wait` today. */
  reason: string;
  /** The message the user sent with the release; absent for a plain stop. */
  message?: string;
  /** How long the wait had run when it ended. */
  elapsedMs?: number;
  /** How much of the wait was left when it ended. */
  remainingMs?: number;
}

const ASYNC_CONVERSATION_PREFIX = 'conversation:';

/**
 * Reads the release record out of an async wait's result text.
 *
 * The result is the rendered tool output, whose information lines read
 * `key: value`; the record is one line of compact JSON, so a truncated result
 * has no record at all rather than half of one.
 */
export function parseAsyncWaitReleaseRecord(output: string): AsyncWaitReleaseRecord | undefined {
  for (const line of output.split('\n')) {
    const trimmed = line.trim();
    if (!trimmed.startsWith(ASYNC_CONVERSATION_PREFIX)) {
      continue;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(trimmed.slice(ASYNC_CONVERSATION_PREFIX.length).trim()) as unknown;
    } catch {
      return undefined;
    }
    const record = recordOf(parsed);
    if (record === undefined || typeof record.reason !== 'string') {
      return undefined;
    }
    const message = typeof record.message === 'string' ? record.message.trim() : '';
    return {
      reason: record.reason,
      message: message.length > 0 ? message : undefined,
      elapsedMs: finiteNumber(record.elapsed_ms),
      remainingMs: finiteNumber(record.remaining_ms),
    };
  }
  return undefined;
}

/**
 * The conversation a finished async wait left behind, as the panel reads it
 * back: the agent's message from the call, then the user's release message.
 *
 * Only a release that carried a message makes a conversation — a plain stop has
 * nothing to say back, and a wait that ended on its own is read from the call
 * itself. The agent entry keeps the call's id so the panel's reply card
 * recognizes it instead of showing the same text twice.
 */
export function seedWaitThreadFromCall(
  callId: string,
  callMessages: string | undefined,
  release: AsyncWaitReleaseRecord | undefined,
): WaitConversationMessage[] {
  const message = release?.message;
  if (message === undefined) {
    return [];
  }
  const thread: WaitConversationMessage[] = [];
  const agentText = callMessages?.trim();
  if (agentText !== undefined && agentText.length > 0) {
    thread.push({id: `call-${callId}`, role: 'agent', text: agentText, callId});
  }
  thread.push({id: `release-${callId}`, role: 'user', text: message, callId});
  return thread;
}

export function createWaitReleaseRequestId(): string {
  const randomUuid = globalThis.crypto?.randomUUID?.();
  if (typeof randomUuid === 'string' && randomUuid.length > 0) {
    return randomUuid;
  }
  return `wr_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}`;
}

const utf8Encoder = new TextEncoder();

export function utf8ByteLength(value: string): number {
  return utf8Encoder.encode(value).length;
}

export function validateWaitReleaseMessage(
  raw: string,
  maxBytes: number = WAIT_RELEASE_MAX_MESSAGE_BYTES,
): {ok: true; message: string | undefined} | {ok: false; error: string} {
  const trimmed = raw.trim();
  if (trimmed.length === 0) {
    return {ok: true, message: undefined};
  }
  if (utf8ByteLength(trimmed) > maxBytes) {
    return {
      ok: false,
      error: `Message exceeds the ${maxBytes}-byte limit.`,
    };
  }
  return {ok: true, message: trimmed};
}

export function formatWaitCountdown(deadlineAt: string, nowMs: number): string {
  const deadlineMs = Date.parse(deadlineAt);
  if (Number.isNaN(deadlineMs)) {
    return '';
  }
  const remainingMs = deadlineMs - nowMs;
  if (remainingMs <= 0) {
    return '0s left';
  }
  const totalSeconds = Math.ceil(remainingMs / 1000);
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  if (hours > 0) {
    return minutes > 0 ? `${hours}h ${minutes}m left` : `${hours}h left`;
  }
  if (minutes > 0) {
    return seconds > 0 ? `${minutes}m ${seconds}s left` : `${minutes}m left`;
  }
  return `${seconds}s left`;
}

function appendUniqueCallMessages(
  thread: readonly WaitConversationMessage[],
  callMessages?: Record<string, string>,
): WaitConversationMessage[] {
  if (callMessages === undefined) {
    return thread as WaitConversationMessage[];
  }
  let nextThread: WaitConversationMessage[] | undefined;
  for (const [callId, rawText] of Object.entries(callMessages)) {
    const trimmed = rawText.trim();
    if (trimmed.length === 0) {
      continue;
    }
    const list = nextThread ?? thread;
    const alreadyRecorded = list.some(
      item => item.role === 'agent' && item.callId === callId && item.text === trimmed,
    );
    if (alreadyRecorded) {
      continue;
    }
    nextThread ??= [...thread];
    nextThread.push({
      id: `call-${callId}`,
      role: 'agent',
      text: trimmed,
      callId,
    });
  }
  return nextThread ?? (thread as WaitConversationMessage[]);
}

export function applyWaitControlsToBoxState(
  box: WaitBoxViewState | undefined,
  state: WaitControlsState,
): WaitBoxViewState | undefined {
  const reply = state.latest_reply;
  const seenReplySeq = box?.seenReplySeq ?? 0;
  if (reply !== undefined && reply.seq > seenReplySeq) {
    const matchingActive =
      state.active.find(entry => entry.call_id === reply.call_id && entry.can_stop) ??
      state.active.find(entry => entry.can_stop);
    const entryId = `reply-${reply.seq}-${reply.call_id}`;
    const existingThread = box?.thread ?? [];
    const alreadyHasReply = existingThread.some(
      item =>
        item.id === entryId ||
        (item.role === 'agent' && item.callId === reply.call_id && item.text === reply.messages),
    );
    const withReply = alreadyHasReply
      ? existingThread
      : [
          ...existingThread,
          {
            id: entryId,
            role: 'agent' as const,
            text: reply.messages,
            callId: reply.call_id,
          },
        ];
    const nextThread = appendUniqueCallMessages(withReply, state.call_messages);
    return {
      isOpen: true,
      callId: reply.call_id,
      waitId: matchingActive?.wait_id,
      selectedMessages: reply.messages,
      draft: box?.draft ?? '',
      isSubmitting: box?.isSubmitting ?? false,
      error: null,
      seenReplySeq: reply.seq,
      thread: nextThread,
      // The agent answering from inside a wait means the conversation is
      // running again: this reply came from a live call.
      canMessage: true,
    };
  }
  if (box === undefined) {
    return undefined;
  }
  const currentStillActive =
    box.waitId !== undefined &&
    state.active.some(entry => entry.wait_id === box.waitId && entry.can_stop);
  let nextWaitId = currentStillActive ? box.waitId : undefined;
  if (nextWaitId === undefined) {
    const rebound =
      (box.callId !== undefined
        ? state.active.find(entry => entry.call_id === box.callId && entry.can_stop)
        : undefined) ?? state.active.find(entry => entry.can_stop);
    nextWaitId = rebound?.wait_id;
  }
  const liveMessages =
    box.callId !== undefined ? state.call_messages?.[box.callId]?.trim() : undefined;
  const nextSelectedMessages =
    liveMessages !== undefined && liveMessages.length > 0
      ? liveMessages
      : box.selectedMessages;
  const nextThread = box.isOpen
    ? appendUniqueCallMessages(box.thread, state.call_messages)
    : box.thread;
  if (
    nextWaitId === box.waitId &&
    nextSelectedMessages === box.selectedMessages &&
    nextThread === box.thread
  ) {
    return box;
  }
  return {
    ...box,
    waitId: nextWaitId,
    selectedMessages: nextSelectedMessages,
    thread: nextThread,
  };
}

export function openWaitBoxForCall(
  box: WaitBoxViewState | undefined,
  callId: string,
  waitControls?: WaitControlsState,
  selectedMessages?: string,
  release?: AsyncWaitReleaseRecord,
): WaitBoxViewState {
  const activeForCall = findActiveWaitForCall(callId, waitControls);
  // This conversation's own wait, never another call's: the panel belongs to
  // the row it was opened from, and stopping a wait that row is not showing
  // would act on something the user did not point at.
  const targetActive = activeForCall?.can_stop === true ? activeForCall : undefined;
  const trimmedSelected = selectedMessages?.trim();
  const resolvedMessages =
    trimmedSelected && trimmedSelected.length > 0
      ? trimmedSelected
      : waitControls?.call_messages?.[callId]?.trim() ||
        activeForCall?.messages?.trim() ||
        undefined;
  // A conversation the user clicks into after its turn is over has no live
  // messages to replay: what it said is in the call and in the wait's own
  // release record, so the thread starts from those instead of from nothing.
  // Another finished call's thread must not bleed into this one if the user
  // steps between two waits in history.
  const existingThread = box?.thread ?? [];
  const belongsToThisCall =
    box?.callId === callId || existingThread.some(item => item.callId === callId);
  const keepExistingThread =
    existingThread.length > 0 && (belongsToThisCall || targetActive !== undefined);
  return {
    isOpen: true,
    callId,
    waitId: targetActive?.wait_id,
    selectedMessages: resolvedMessages,
    draft: box?.draft ?? '',
    isSubmitting: box?.isSubmitting ?? false,
    error: null,
    seenReplySeq: box?.seenReplySeq ?? 0,
    thread: keepExistingThread
      ? existingThread
      : seedWaitThreadFromCall(callId, resolvedMessages, release),
    canMessage: targetActive !== undefined,
  };
}

export function resolveActiveWaitForBox(
  box: WaitBoxViewState | undefined,
  waitControls?: WaitControlsState,
): WaitControlActive | undefined {
  if (box === undefined || !box.isOpen || waitControls === undefined) {
    return undefined;
  }
  if (box.waitId !== undefined) {
    const byWaitId = waitControls.active.find(
      entry => entry.wait_id === box.waitId && entry.can_stop,
    );
    if (byWaitId !== undefined) {
      return byWaitId;
    }
  }
  if (box.callId !== undefined) {
    const byCallId = waitControls.active.find(
      entry => entry.call_id === box.callId && entry.can_stop,
    );
    if (byCallId !== undefined) {
      return byCallId;
    }
  }
  // No entry for this conversation: another call's wait is not this panel's to
  // stop. A box that is still live without one is a steer-only turn.
  return undefined;
}

export function closeWaitBoxState(
  box: WaitBoxViewState | undefined,
): WaitBoxViewState | undefined {
  if (box === undefined) {
    return undefined;
  }
  if (box.draft === '' && box.thread.length === 0 && box.seenReplySeq === 0) {
    return undefined;
  }
  return {
    ...box,
    isOpen: false,
    error: null,
  };
}

export function completeWaitReleaseInBoxState(
  box: WaitBoxViewState | undefined,
  waitId: string,
  requestId: string,
  sentMessage: string | undefined,
): WaitBoxViewState {
  const base: WaitBoxViewState = box ?? {
    isOpen: false,
    draft: '',
    isSubmitting: false,
    error: null,
    seenReplySeq: 0,
    thread: [],
    canMessage: true,
  };
  const hasMessage = sentMessage !== undefined && sentMessage.length > 0;
  const nextThread = hasMessage
    ? [
        ...base.thread,
        {
          id: `user-${requestId}`,
          role: 'user' as const,
          text: sentMessage,
          waitId,
        },
      ]
    : base.thread;
  return {
    ...base,
    isOpen: hasMessage,
    waitId: undefined,
    draft: '',
    isSubmitting: false,
    error: null,
    thread: nextThread,
    // Releasing does not end the turn: the user can still steer it, and the
    // box keeps saying so until the run itself ends.
    canMessage: true,
  };
}

export function completeWaitSteerInBoxState(
  box: WaitBoxViewState | undefined,
  requestId: string,
  sentMessage: string,
): WaitBoxViewState {
  const base: WaitBoxViewState = box ?? {
    isOpen: true,
    draft: '',
    isSubmitting: false,
    error: null,
    seenReplySeq: 0,
    thread: [],
    canMessage: true,
  };
  return {
    ...base,
    isOpen: true,
    waitId: undefined,
    draft: '',
    isSubmitting: false,
    error: null,
    thread: [
      ...base.thread,
      {
        id: `user-${requestId}`,
        role: 'user' as const,
        text: sentMessage,
      },
    ],
    canMessage: true,
  };
}

export function failWaitReleaseInBoxState(
  box: WaitBoxViewState | undefined,
  error: string,
): WaitBoxViewState | undefined {
  if (box === undefined) {
    return undefined;
  }
  return {
    ...box,
    isSubmitting: false,
    error,
  };
}

export function settleWaitBoxOnRunEnd(
  box: WaitBoxViewState | undefined,
  finalReplyText?: string,
): WaitBoxViewState | undefined {
  if (box === undefined) {
    return undefined;
  }
  if (!box.isOpen && box.draft === '') {
    return undefined;
  }
  const trimmedFinal = finalReplyText?.trim();
  const lastEntry = box.thread[box.thread.length - 1];
  const shouldAppendFinal =
    box.isOpen &&
    trimmedFinal !== undefined &&
    trimmedFinal.length > 0 &&
    !(lastEntry?.role === 'agent' && lastEntry.text === trimmedFinal);
  const nextThread = shouldAppendFinal
    ? [
        ...box.thread,
        {
          id: `final-${box.thread.length}`,
          role: 'agent' as const,
          text: trimmedFinal,
        },
      ]
    : box.thread;
  return {
    ...box,
    isSubmitting: false,
    waitId: undefined,
    thread: nextThread,
    // The turn this conversation belonged to is over: the thread stays to be
    // read, and the input goes with it.
    canMessage: false,
  };
}
