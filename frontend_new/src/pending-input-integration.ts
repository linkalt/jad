/**
 * @file pending-input-integration.ts
 * @input Lifecycle-owned pending initiating/steering actions, their presentation ops, canonical snapshot publications and steer POSTs
 * @output Per-view pending overlay presentation state, the canonical-plus-overlay transcript merge, unique local actions/tokens,
 *   the shared owned-steer submission seam and the user-facing notice of a dropped or unsaved steering message
 * @position Step 16 input-only adapter between `TranscriptLifecycle` (sole owner of attempts, frontiers and pending
 *   bookkeeping) and App's React state; the assistant representation is `assistant-presentation.ts`
 *
 * Presentation contract:
 * - Canonical rows stay in App's threads; overlays live here and are merged at render time, never spliced into
 *   canonical arrays, so a later snapshot is never mistaken for, or replaced by, a merged list.
 * - Ops arrive in lifecycle order (`TranscriptLifecycleOptions.onPendingInputs`) and are applied by pure
 *   React updaters in that same queue order.
 * - A lifecycle retirement only marks an overlay retired at the snapshot's request ordinal. The overlay stays
 *   visible until a canonical publication at or after that ordinal is actually applied by React, so a delayed
 *   React ownership/ticket rejection of the canonical write cannot make the action disappear. The canonical
 *   write and its overlay pruning share one memoized `createPublicationDecision`, so both updaters agree.
 * - Failure/drop dispositions remove the overlay immediately: such an action was never saved.
 * - Reset/disposal (`clear`) drops every overlay; a new attempt (`attempt`) drops the earlier attempt's
 *   unretired overlays only.
 */

import type {MessageRecord} from './app-types.ts';
import {isValidClientMessageId, type WebUiMessageSettings} from './message-annotations.ts';
import type {PendingInputDisposition} from './pending-run-inputs.ts';
import type {TranscriptLifecycle} from './transcript-lifecycle.ts';

/** Where an overlay is shown relative to the canonical rows it was created next to. */
export type PendingOverlayAnchor =
  | {readonly kind: 'start'}
  | {readonly kind: 'after'; readonly messageId: string}
  | {readonly kind: 'end'};

export interface PendingOverlayItem<M = MessageRecord> {
  readonly localId: string;
  readonly message: M;
  readonly anchor: PendingOverlayAnchor;
  /** Request ordinal of the snapshot whose reconciliation retired this action. */
  readonly retiredAtOrdinal?: number;
}

export interface PendingPresentationView<M = MessageRecord> {
  readonly items: readonly PendingOverlayItem<M>[];
  /** Highest request ordinal whose canonical rows React actually published for the view. */
  readonly canonicalOrdinal: number;
}

export type PendingPresentationState<M = MessageRecord> = Readonly<
  Record<string, PendingPresentationView<M>>
>;

export type PendingPresentationOp =
  /** Reset or disposal: the view's canonical rows are gone too, so every overlay goes. */
  | {readonly kind: 'clear'; readonly viewKey: string}
  /**
   * A new attempt replaces the earlier attempt's pending actions; actions already retired by a snapshot
   * whose canonical rows React has not published yet stay until such a publication.
   */
  | {
      readonly kind: 'attempt';
      readonly viewKey: string;
      /** The new attempt, and its turn when known at begin (attach); the assistant presentation's owner. */
      readonly attemptId: number;
      readonly turnId?: string;
    }
  /**
   * The lifecycle recorded the attempt's terminal (once per attempt). It changes no overlay; the assistant
   * presentation stamps the revision this terminal witnessed (`AssistantPresentation.terminalRevision`).
   */
  | {readonly kind: 'terminal'; readonly viewKey: string; readonly attemptId: number}
  | {
      readonly kind: 'add';
      readonly viewKey: string;
      readonly localId: string;
      readonly message: MessageRecord;
      readonly anchor: PendingOverlayAnchor;
    }
  | {readonly kind: 'remove'; readonly viewKey: string; readonly localIds: readonly string[]}
  /**
   * The accepted settings of an overlay that already exists, once. It patches only that overlay's own
   * settings: anchor and retirement are kept, and no overlay is ever created or brought back.
   */
  | {
      readonly kind: 'settings';
      readonly viewKey: string;
      readonly localId: string;
      readonly settings: WebUiMessageSettings;
    }
  | {
      readonly kind: 'canonical';
      readonly viewKey: string;
      readonly ordinal: number;
      readonly retiredLocalIds: readonly string[];
      /** Whether React applied this snapshot's canonical rows; memoized, shared with the threads updater. */
      readonly isPublished: () => boolean;
    };

export const EMPTY_PENDING_PRESENTATION: PendingPresentationState = {};

function withoutView<M>(
  state: PendingPresentationState<M>,
  viewKey: string,
): PendingPresentationState<M> {
  if (!Object.prototype.hasOwnProperty.call(state, viewKey)) {
    return state;
  }
  const next = {...state};
  delete next[viewKey];
  return next;
}

function withView<M>(
  state: PendingPresentationState<M>,
  viewKey: string,
  view: PendingPresentationView<M>,
): PendingPresentationState<M> {
  if (view.items.length === 0) {
    return withoutView(state, viewKey);
  }
  return {...state, [viewKey]: view};
}

/** Pure presentation transition for one lifecycle op; safe to run (and re-run) inside a React updater. */
export function applyPendingPresentationOp(
  state: PendingPresentationState,
  op: PendingPresentationOp,
): PendingPresentationState {
  const view = state[op.viewKey];
  switch (op.kind) {
    case 'clear':
      return withoutView(state, op.viewKey);
    case 'attempt': {
      if (view === undefined) {
        return state;
      }
      const items = view.items.filter(item => item.retiredAtOrdinal !== undefined);
      return items.length === view.items.length
        ? state
        : withView(state, op.viewKey, {...view, items});
    }
    case 'terminal':
      return state;
    case 'add': {
      if (view?.items.some(item => item.localId === op.localId) === true) {
        return state;
      }
      return withView(state, op.viewKey, {
        items: [...(view?.items ?? []), {localId: op.localId, message: op.message, anchor: op.anchor}],
        canonicalOrdinal: view?.canonicalOrdinal ?? 0,
      });
    }
    case 'remove': {
      if (view === undefined || op.localIds.length === 0) {
        return state;
      }
      const removed = new Set(op.localIds);
      const items = view.items.filter(item => !removed.has(item.localId));
      return items.length === view.items.length
        ? state
        : withView(state, op.viewKey, {...view, items});
    }
    case 'settings': {
      const index = view?.items.findIndex(item => item.localId === op.localId) ?? -1;
      if (view === undefined || index < 0 || view.items[index].message.settings !== undefined) {
        return state;
      }
      const items = view.items.slice();
      items[index] = {
        ...items[index],
        message: {...items[index].message, settings: {...op.settings}},
      };
      return {...state, [op.viewKey]: {...view, items}};
    }
    case 'canonical': {
      if (view === undefined) {
        return state;
      }
      const retired = new Set(op.retiredLocalIds);
      let changed = false;
      let items = view.items.map(item => {
        if (!retired.has(item.localId) || item.retiredAtOrdinal !== undefined) {
          return item;
        }
        changed = true;
        return {...item, retiredAtOrdinal: op.ordinal};
      });
      let canonicalOrdinal = view.canonicalOrdinal;
      if (op.isPublished() && op.ordinal > canonicalOrdinal) {
        canonicalOrdinal = op.ordinal;
        changed = true;
      }
      const visible = items.filter(
        item => item.retiredAtOrdinal === undefined || item.retiredAtOrdinal > canonicalOrdinal,
      );
      if (visible.length !== items.length) {
        items = visible;
        changed = true;
      }
      return changed ? withView(state, op.viewKey, {items, canonicalOrdinal}) : state;
    }
  }
}

/**
 * The anchor of an action created while `canonical` is the view's published transcript. While the view
 * shows live assistant content that no canonical row holds yet (`liveContentShown`), the action follows
 * that content, so it goes last: rows that later publish the content are older than the action.
 */
export function pendingAnchorFor(
  canonical: readonly {readonly id: string}[] | undefined,
  liveContentShown = false,
): PendingOverlayAnchor {
  if (canonical === undefined || liveContentShown) {
    return {kind: 'end'};
  }
  const last = canonical[canonical.length - 1];
  return last === undefined ? {kind: 'start'} : {kind: 'after', messageId: last.id};
}

/**
 * Canonical rows plus the view's visible overlays. An overlay follows the row it was created after (rows
 * appended locally later, such as a completed reply, stay after it); if that row is gone it goes last.
 * Order among overlays is creation order. Never matches by text.
 */
export function mergePendingOverlays<M extends {readonly id: string}>(
  canonical: readonly M[],
  view: PendingPresentationView<M> | undefined,
): readonly M[] {
  if (view === undefined || view.items.length === 0) {
    return canonical;
  }
  const ids = new Set(canonical.map(message => message.id));
  const atStart: M[] = [];
  const atEnd: M[] = [];
  const afterId = new Map<string, M[]>();
  for (const item of view.items) {
    const anchor = item.anchor;
    if (anchor.kind === 'start') {
      atStart.push(item.message);
    } else if (anchor.kind === 'after' && ids.has(anchor.messageId)) {
      const group = afterId.get(anchor.messageId);
      if (group === undefined) {
        afterId.set(anchor.messageId, [item.message]);
      } else {
        group.push(item.message);
      }
    } else {
      atEnd.push(item.message);
    }
  }
  const merged: M[] = [...atStart];
  for (const message of canonical) {
    merged.push(message);
    const group = afterId.get(message.id);
    if (group !== undefined) {
      merged.push(...group);
      afterId.delete(message.id);
    }
  }
  merged.push(...atEnd);
  return merged;
}

/**
 * One publication decision shared by every updater of one snapshot commit. The first evaluation (eager
 * at enqueue or during render) fixes the answer, so the canonical rows and the overlay pruning can never
 * disagree even when React runs the two updaters at different times.
 */
export function createPublicationDecision(check: () => boolean): () => boolean {
  let decided: boolean | undefined;
  return () => {
    if (decided === undefined) {
      decided = check();
    }
    return decided;
  };
}

export interface PendingInputAction {
  /** Unique within this page; also the overlay's message id. */
  readonly localId: string;
  /** Optional correlation token; absent when no random source exists. Not an idempotency key. */
  readonly clientMessageId?: string;
}

let nextLocalAction = 0;

function randomClientMessageId(randomUUID: (() => string) | undefined): string | undefined {
  if (randomUUID === undefined) {
    return undefined;
  }
  try {
    const value = randomUUID();
    return isValidClientMessageId(value) ? value : undefined;
  } catch {
    return undefined;
  }
}

/**
 * Creates one local user action. Equal text or the same clock never share an id: the id comes from a
 * page-wide counter. The token is random (so it cannot collide with another tab's) or absent; a missing
 * random source never blocks sending.
 */
export function createPendingInputAction(
  options: {readonly randomUUID?: () => string} = {},
): PendingInputAction {
  nextLocalAction += 1;
  const cryptoSource = (globalThis as {crypto?: {randomUUID?: () => string}}).crypto;
  const randomUUID =
    'randomUUID' in options
      ? options.randomUUID
      : typeof cryptoSource?.randomUUID === 'function'
        ? () => cryptoSource.randomUUID!()
        : undefined;
  const clientMessageId = randomClientMessageId(randomUUID);
  return {
    localId: `local-input-${nextLocalAction}`,
    ...(clientMessageId === undefined ? {} : {clientMessageId}),
  };
}

/** The notice for a steering message the server reports it did not save; none for request failures. */
export function pendingDispositionNotice(
  disposition: PendingInputDisposition,
): {readonly title: string; readonly message: string} | undefined {
  if (disposition.outcome === 'request_failed') {
    return undefined;
  }
  if (disposition.outcome === 'write_failed') {
    return {
      title: 'Steering message not saved',
      message: 'The server could not store the steering message, so the agent did not receive it.',
    };
  }
  return {
    title: 'Steering message not used',
    message: 'The server dropped the steering message before saving it, so the agent did not receive it.',
  };
}

export interface OwnedSteerResult<R> {
  readonly result: R;
  /** Dispositions the late HTTP sequence resolved (for example an earlier buffered drop). */
  readonly dispositions: readonly PendingInputDisposition[];
}

/**
 * The one steering submission seam both App steer POST boundaries use.
 *
 * When the view has a current, non-terminal owned attempt, one local action (and optional token) is created
 * and registered before the request can race with SSE; the POST reuses the token; HTTP 202 records the
 * enqueue sequence only; a definitive rejection (`isDefinitiveRejection`) retires the overlay before the
 * error reaches the caller, so a follow-up turn never leaves a duplicate bubble. An ambiguous failure
 * (timeout, network, malformed 2xx) keeps the overlay pending. Without an owned attempt the request is sent
 * as before, without a token, and a successful one only asks for the view's refresh. Late results for a
 * replaced/reset/disposed attempt are ignored by the lifecycle.
 */
export async function sendOwnedSteer<R extends {readonly sequence?: number}>(params: {
  readonly lifecycle: TranscriptLifecycle;
  readonly viewKey: string;
  readonly text: string;
  readonly timestamp: string;
  readonly anchor: PendingOverlayAnchor;
  readonly send: (clientMessageId: string | undefined) => Promise<R>;
  readonly isDefinitiveRejection: (error: unknown) => boolean;
  readonly onUntracked?: () => void;
}): Promise<OwnedSteerResult<R>> {
  const {lifecycle, viewKey} = params;
  const attemptId = lifecycle.steerableAttempt(viewKey);
  let action: PendingInputAction | undefined;
  if (attemptId !== undefined) {
    const created = createPendingInputAction();
    const message: MessageRecord = {
      id: created.localId,
      sender: 'user',
      text: params.text,
      timestamp: params.timestamp,
    };
    if (
      lifecycle.enqueuePendingInput(viewKey, attemptId, {
        origin: 'steer',
        localId: created.localId,
        message,
        ...(created.clientMessageId === undefined ? {} : {clientMessageId: created.clientMessageId}),
        anchor: params.anchor,
      })
    ) {
      action = created;
    }
  }
  let result: R;
  try {
    result = await params.send(action?.clientMessageId);
  } catch (error) {
    if (action !== undefined && attemptId !== undefined && params.isDefinitiveRejection(error)) {
      lifecycle.failPendingInputRequest(
        viewKey,
        attemptId,
        action.localId,
        error instanceof Error ? error.message : String(error),
      );
    }
    throw error;
  }
  if (action === undefined || attemptId === undefined) {
    params.onUntracked?.();
    return {result, dispositions: []};
  }
  return {
    result,
    dispositions: lifecycle.recordSteerEnqueued(viewKey, attemptId, action.localId, result.sequence),
  };
}
