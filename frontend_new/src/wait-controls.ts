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
    const nextThread = existingThread.some(item => item.id === entryId)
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
    };
  }
  if (box === undefined) {
    return undefined;
  }
  if (box.callId === undefined) {
    return box;
  }
  const liveMessages = state.call_messages?.[box.callId]?.trim();
  const nextSelectedMessages =
    liveMessages !== undefined && liveMessages.length > 0
      ? liveMessages
      : box.selectedMessages;
  const matchingActive =
    box.waitId === undefined
      ? state.active.find(entry => entry.call_id === box.callId && entry.can_stop)
      : undefined;
  if (nextSelectedMessages === box.selectedMessages && matchingActive === undefined) {
    return box;
  }
  return {
    ...box,
    ...(matchingActive === undefined ? {} : {waitId: matchingActive.wait_id}),
    selectedMessages: nextSelectedMessages,
  };
}

export function openWaitBoxForCall(
  box: WaitBoxViewState | undefined,
  callId: string,
  waitControls?: WaitControlsState,
  selectedMessages?: string,
): WaitBoxViewState {
  const activeForCall = findActiveWaitForCall(callId, waitControls);
  const targetActive = activeForCall?.can_stop
    ? activeForCall
    : waitControls?.active.find(entry => entry.can_stop);
  const trimmedSelected = selectedMessages?.trim();
  const resolvedMessages =
    trimmedSelected && trimmedSelected.length > 0
      ? trimmedSelected
      : waitControls?.call_messages?.[callId]?.trim() ||
        activeForCall?.messages?.trim() ||
        undefined;
  return {
    isOpen: true,
    callId,
    waitId: targetActive?.wait_id,
    selectedMessages: resolvedMessages,
    draft: box?.draft ?? '',
    isSubmitting: box?.isSubmitting ?? false,
    error: null,
    seenReplySeq: box?.seenReplySeq ?? 0,
    thread: box?.thread ?? [],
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
    return waitControls.active.find(
      entry => entry.wait_id === box.waitId && entry.can_stop,
    );
  }
  if (box.callId !== undefined) {
    return (
      waitControls.active.find(
        entry => entry.call_id === box.callId && entry.can_stop,
      ) ?? waitControls.active.find(entry => entry.can_stop)
    );
  }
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
  };
  const nextThread =
    sentMessage !== undefined && sentMessage.length > 0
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
    isOpen: false,
    waitId: undefined,
    draft: '',
    isSubmitting: false,
    error: null,
    thread: nextThread,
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
): WaitBoxViewState | undefined {
  if (box === undefined) {
    return undefined;
  }
  if (!box.isOpen && box.draft === '') {
    return undefined;
  }
  return {
    ...box,
    isSubmitting: false,
    waitId: undefined,
  };
}
