/**
 * @file pending-run-inputs.ts
 * @input Owned initiating/steering input overlays, late HTTP 202 enqueue sequences, SSE input/steer/steer_state/steer_dropped markers, and canonical snapshots
 * @output Reconciled message lists, updated compact pending overlays, and explicit dropped/failed input dispositions
 * @position Step 14 pure pending-input reconciliation & causal overlay state (consumed by Step 16 App submit/steer/SSE integration)
 *
 * Preconditions & contracts for Step 16 consumers:
 * - Only outstanding overlays and compact progress needed for them are retained (never a
 *   permanent input/event archive). Call `beginPendingRunAttempt` on submit/attach and
 *   `clearPendingInputsForView` on reset/dispose.
 * - `recordSteerEnqueued` records enqueue sequence ONLY (positive safe integer `1..MAX_SAFE_INTEGER`,
 *   never fabricating `0` for initiating inputs or invalid sequences), joining seamlessly with
 *   earlier SSE `steer` / `steer_state` / `steer_dropped` frames when notifications beat HTTP 202.
 * - Canonical row matching uses ONLY exact persisted user row IDs (`persistedMessageId`) or
 *   unambiguous validated `ui.clientMessageId` on user rows within the same owned attempt/turn.
 *   Text, timestamps, and last-user positions are never used to match or deduplicate rows.
 * - Absent-row retirement (paging/compaction/no-visible-user) requires `isApplicableFullSnapshot: true`
 *   AND `snapshotCapturedFrontier >= entry.evidenceFrontier` (where `evidenceFrontier` comes from
 *   positive append evidence or an owned FIFO `persisted_through` watermark covering `entry.sequence`).
 * - Confirmed `closed: true` + valid `persisted_through` splits known-sequence persisted prefix
 *   from known-sequence unsaved suffix (emitted as explicit `'dropped'` dispositions); entries of
 *   unknown sequence remain unresolved rather than implicitly saved or dropped.
 */

import type {MessageRecord} from './app-types.ts';
import {
  isValidClientMessageId,
  parseMessageUI,
  parseNonnegativeSafeInteger,
  parseSteerSequence,
  type RunInputAcceptedEvent,
  type RunSteerDroppedEvent,
  type RunSteerEvent,
  type RunSteerStateEvent,
} from './message-annotations.ts';

export type PendingInputOrigin = 'initiating' | 'steer';

export type PendingInputOutcome = 'dropped' | 'write_failed' | 'request_failed';

export interface PendingInputDisposition {
  readonly localId: string;
  readonly viewKey: string;
  readonly attemptId: number;
  readonly origin: PendingInputOrigin;
  readonly outcome: PendingInputOutcome;
  /** Tri-state wire flag: `undefined` when omitted/malformed on wire, never defaulted to `false`. */
  readonly writeFailed?: boolean;
  readonly clientMessageId?: string;
  readonly sequence?: number;
  readonly message: MessageRecord;
  readonly reason?: string;
}

export interface PendingRunInputEntry {
  readonly localId: string;
  readonly viewKey: string;
  readonly attemptId: number;
  readonly origin: PendingInputOrigin;
  readonly clientMessageId?: string;
  readonly turnId?: string;
  readonly sequence?: number;
  readonly hasMessage?: boolean;
  readonly persistedMessageId?: string;
  readonly evidenceFrontier?: number;
  readonly provenPersisted: boolean;
  readonly message: MessageRecord;
}

export interface InitiatingAcceptanceSlot {
  readonly hasMessage?: boolean;
  readonly messageId?: string;
  readonly clientMessageId?: string;
  readonly evidenceFrontier: number;
}

export interface CompactSteerMarker {
  readonly sequence: number;
  readonly hasMessage?: boolean;
  readonly messageId?: string;
  readonly clientMessageId?: string;
  readonly evidenceFrontier: number;
}

export interface CompactDropMarker {
  readonly sequence: number;
  readonly clientMessageId?: string;
  readonly writeFailed?: boolean;
}

export interface ViewPendingInputsState {
  readonly viewKey: string;
  readonly attemptId: number;
  readonly turnId?: string;
  readonly entries: readonly PendingRunInputEntry[];
  readonly initiatingSlot?: InitiatingAcceptanceSlot;
  readonly persistedThrough?: number;
  readonly persistedThroughFrontier?: number;
  readonly steerClosed: boolean;
  readonly bufferedMarkersBySequence: Readonly<Record<number, CompactSteerMarker>>;
  readonly droppedBySequence: Readonly<Record<number, CompactDropMarker>>;
  readonly retiredDroppedLocalIds: readonly string[];
}

export interface PendingRunInputsState {
  readonly views: Readonly<Record<string, ViewPendingInputsState>>;
}

export interface SteerEnqueuedResult {
  readonly state: PendingRunInputsState;
  readonly matched: boolean;
  readonly disposition?: PendingInputDisposition;
}

export interface MarkerApplyResult {
  readonly state: PendingRunInputsState;
  readonly applied: boolean;
  readonly legacyRefreshHint: boolean;
  readonly dispositions: readonly PendingInputDisposition[];
}

export interface ReconcileSnapshotInput {
  readonly viewKey: string;
  readonly canonicalMessages: readonly MessageRecord[];
  readonly isApplicableFullSnapshot: boolean;
  readonly snapshotCapturedFrontier: number;
  readonly attemptId?: number;
}

export interface ReconcilePendingInputsResult {
  readonly state: PendingRunInputsState;
  readonly messages: readonly MessageRecord[];
  readonly retiredLocalIds: readonly string[];
  readonly remainingCount: number;
}

export const EMPTY_PENDING_RUN_INPUTS_STATE: PendingRunInputsState = {
  views: {},
};

function nonemptyString(value: unknown): string | undefined {
  return typeof value === 'string' && value.length > 0 ? value : undefined;
}

function cloneMessageRecord(message: MessageRecord): MessageRecord {
  return {
    ...message,
    ...(message.sentImages === undefined ? {} : {sentImages: [...message.sentImages]}),
    ...(message.sentFiles === undefined ? {} : {sentFiles: [...message.sentFiles]}),
    ...(message.parts === undefined ? {} : {parts: [...message.parts]}),
    ...(message.reasoning === undefined ? {} : {reasoning: [...message.reasoning]}),
    ...(message.tools === undefined ? {} : {tools: [...message.tools]}),
    ...(message.responseIds === undefined ? {} : {responseIds: [...message.responseIds]}),
  };
}

function updateView(
  state: PendingRunInputsState,
  view: ViewPendingInputsState,
): PendingRunInputsState {
  return {
    ...state,
    views: {...state.views, [view.viewKey]: view},
  };
}

function matchesOwnedView(
  view: ViewPendingInputsState | undefined,
  attemptId: number,
  turnId?: string,
): view is ViewPendingInputsState {
  if (view === undefined || view.attemptId !== attemptId) {
    return false;
  }
  if (turnId !== undefined) {
    if (view.turnId === undefined || view.turnId !== turnId) {
      return false;
    }
  }
  return true;
}

function pruneBufferedState(view: ViewPendingInputsState): ViewPendingInputsState {
  const hasUnknownSequenceSteer = view.entries.some(
    entry => entry.origin === 'steer' && entry.sequence === undefined,
  );
  if (hasUnknownSequenceSteer) {
    return view;
  }
  if (
    Object.keys(view.bufferedMarkersBySequence).length === 0 &&
    (view.entries.length > 0 || Object.keys(view.droppedBySequence).length === 0)
  ) {
    return view;
  }
  return {
    ...view,
    bufferedMarkersBySequence: {},
    ...(view.entries.length === 0 ? {droppedBySequence: {}} : {}),
  };
}

function createDisposition(
  entry: PendingRunInputEntry,
  outcome: PendingInputOutcome,
  options?: {readonly writeFailed?: boolean; readonly reason?: string},
): PendingInputDisposition {
  return {
    localId: entry.localId,
    viewKey: entry.viewKey,
    attemptId: entry.attemptId,
    origin: entry.origin,
    outcome,
    ...(options?.writeFailed === undefined ? {} : {writeFailed: options.writeFailed}),
    ...(entry.clientMessageId === undefined
      ? {}
      : {clientMessageId: entry.clientMessageId}),
    ...(entry.sequence === undefined ? {} : {sequence: entry.sequence}),
    message: entry.message,
    ...(options?.reason === undefined ? {} : {reason: options.reason}),
  };
}

function isEntryProvenPersisted(
  entry: PendingRunInputEntry,
  persistedThrough: number | undefined,
): boolean {
  if (entry.provenPersisted) {
    return true;
  }
  return (
    entry.origin === 'steer' &&
    entry.sequence !== undefined &&
    persistedThrough !== undefined &&
    entry.sequence <= persistedThrough
  );
}

function kindContradictsOrigin(
  rowKind: string | undefined,
  origin: PendingInputOrigin,
): boolean {
  if (rowKind === undefined) {
    return false;
  }
  if (origin === 'initiating') {
    return rowKind === 'steer' || rowKind === 'stop_hook';
  }
  return rowKind === 'user' || rowKind === 'plan_execute' || rowKind === 'stop_hook';
}

function mergeMessagesWithPending(
  canonicalMessages: readonly MessageRecord[],
  entries: readonly PendingRunInputEntry[],
): readonly MessageRecord[] {
  if (entries.length === 0) {
    return canonicalMessages;
  }
  return [...canonicalMessages, ...entries.map(entry => entry.message)];
}

/**
 * Starts pending-input tracking for a newly owned run attempt on `viewKey`.
 * Replaces any stale pending overlays from an earlier attempt on the same view.
 */
export function beginPendingRunAttempt(
  state: PendingRunInputsState,
  options: {readonly viewKey: string; readonly attemptId: number; readonly turnId?: string},
): PendingRunInputsState {
  const turnId = nonemptyString(options.turnId);
  const view: ViewPendingInputsState = {
    viewKey: options.viewKey,
    attemptId: options.attemptId,
    ...(turnId === undefined ? {} : {turnId}),
    entries: [],
    steerClosed: false,
    bufferedMarkersBySequence: {},
    droppedBySequence: {},
    retiredDroppedLocalIds: [],
  };
  return updateView(state, view);
}

/** Clears all pending overlays and progress for `viewKey` (used on reset/dispose). */
export function clearPendingInputsForView(
  state: PendingRunInputsState,
  viewKey: string,
): PendingRunInputsState {
  if (!Object.prototype.hasOwnProperty.call(state.views, viewKey)) {
    return state;
  }
  const remaining = {...state.views};
  delete remaining[viewKey];
  return {views: remaining};
}

/**
 * Explicitly binds server `turnId` to the active attempt and its pending entries.
 */
export function bindPendingRunTurnId(
  state: PendingRunInputsState,
  viewKey: string,
  attemptId: number,
  turnId: string,
): PendingRunInputsState {
  const validTurnId = nonemptyString(turnId);
  const view = state.views[viewKey];
  if (validTurnId === undefined || view === undefined || view.attemptId !== attemptId) {
    return state;
  }
  if (view.turnId === validTurnId) {
    return state;
  }
  if (view.turnId !== undefined && view.turnId !== validTurnId) {
    return state;
  }
  const nextEntries = view.entries.map(entry =>
    entry.turnId === undefined ? {...entry, turnId: validTurnId} : entry,
  );
  return updateView(state, {
    ...view,
    turnId: validTurnId,
    entries: nextEntries,
  });
}

function enqueueEntry(
  state: PendingRunInputsState,
  origin: PendingInputOrigin,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly localId: string;
    readonly message: MessageRecord;
    readonly clientMessageId?: string;
    readonly turnId?: string;
  },
): PendingRunInputsState {
  const view = state.views[options.viewKey];
  if (view === undefined || view.attemptId !== options.attemptId) {
    return state;
  }
  if (
    view.entries.some(entry => entry.localId === options.localId) ||
    view.retiredDroppedLocalIds.includes(options.localId)
  ) {
    return state;
  }
  const clientMessageId = isValidClientMessageId(options.clientMessageId)
    ? options.clientMessageId
    : undefined;
  const turnId = view.turnId ?? nonemptyString(options.turnId);
  const clonedMessage = cloneMessageRecord(options.message);

  let nextEntry: PendingRunInputEntry = {
    localId: options.localId,
    viewKey: options.viewKey,
    attemptId: options.attemptId,
    origin,
    ...(clientMessageId === undefined ? {} : {clientMessageId}),
    ...(turnId === undefined ? {} : {turnId}),
    provenPersisted: false,
    message: clonedMessage,
  };

  if (origin === 'initiating' && view.initiatingSlot !== undefined) {
    const slot = view.initiatingSlot;
    const clientConflict =
      clientMessageId !== undefined &&
      slot.clientMessageId !== undefined &&
      clientMessageId !== slot.clientMessageId;
    if (!clientConflict && (slot.hasMessage === true || slot.hasMessage === false)) {
      nextEntry = {
        ...nextEntry,
        hasMessage: slot.hasMessage,
        ...(slot.messageId === undefined ? {} : {persistedMessageId: slot.messageId}),
        evidenceFrontier: slot.evidenceFrontier,
        provenPersisted: true,
      };
    }
  }

  return updateView(state, {
    ...view,
    entries: [...view.entries, nextEntry],
  });
}

export function enqueuePendingInitiatingInput(
  state: PendingRunInputsState,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly localId: string;
    readonly message: MessageRecord;
    readonly clientMessageId?: string;
    readonly turnId?: string;
  },
): PendingRunInputsState {
  const view = state.views[options.viewKey];
  if (
    view === undefined ||
    view.attemptId !== options.attemptId ||
    view.entries.some(entry => entry.origin === 'initiating')
  ) {
    return state;
  }
  return enqueueEntry(state, 'initiating', options);
}

export function enqueuePendingSteerInput(
  state: PendingRunInputsState,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly localId: string;
    readonly message: MessageRecord;
    readonly clientMessageId?: string;
    readonly turnId?: string;
  },
): PendingRunInputsState {
  return enqueueEntry(state, 'steer', options);
}

/**
 * Records HTTP 202 steer acceptance (`sequence` only). Joins with any SSE
 * `steer` / `steer_state` / `steer_dropped` frames that arrived before HTTP 202.
 */
export function recordSteerEnqueued(
  state: PendingRunInputsState,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly localId: string;
    readonly sequence?: number;
  },
): SteerEnqueuedResult {
  const view = state.views[options.viewKey];
  if (view === undefined || view.attemptId !== options.attemptId) {
    return {state, matched: false};
  }
  const index = view.entries.findIndex(
    entry => entry.localId === options.localId && entry.origin === 'steer',
  );
  if (index < 0) {
    return {state, matched: false};
  }
  const entry = view.entries[index];
  const validSeq = parseSteerSequence(options.sequence);
  const sequence = entry.sequence ?? validSeq;
  if (sequence === undefined) {
    return {state, matched: true};
  }

  // Check if a drop marker for this sequence already arrived before HTTP 202.
  const priorDrop = view.droppedBySequence[sequence];
  const alreadyProven = isEntryProvenPersisted(entry, view.persistedThrough);
  if (priorDrop !== undefined && !alreadyProven) {
    const clientConflict =
      entry.clientMessageId !== undefined &&
      priorDrop.clientMessageId !== undefined &&
      entry.clientMessageId !== priorDrop.clientMessageId;
    if (!clientConflict) {
      const updatedEntry: PendingRunInputEntry = {...entry, sequence};
      const remainingEntries = view.entries.filter((_, idx) => idx !== index);
      const outcome: PendingInputOutcome =
        priorDrop.writeFailed === true ? 'write_failed' : 'dropped';
      const nextDroppedBySeq = {...view.droppedBySequence};
      delete nextDroppedBySeq[sequence];
      const nextView = pruneBufferedState({
        ...view,
        entries: remainingEntries,
        droppedBySequence: nextDroppedBySeq,
        retiredDroppedLocalIds: [...view.retiredDroppedLocalIds, entry.localId],
      });
      return {
        state: updateView(state, nextView),
        matched: true,
        disposition: createDisposition(updatedEntry, outcome, {
          writeFailed: priorDrop.writeFailed,
        }),
      };
    }
  }

  // Join with any buffered sequenced steer marker that beat HTTP 202.
  const buffered = view.bufferedMarkersBySequence[sequence];
  let updatedEntry: PendingRunInputEntry = {...entry, sequence};
  if (buffered !== undefined) {
    const clientConflict =
      updatedEntry.clientMessageId !== undefined &&
      buffered.clientMessageId !== undefined &&
      updatedEntry.clientMessageId !== buffered.clientMessageId;
    if (!clientConflict) {
      const nextHasMessage = updatedEntry.hasMessage ?? buffered.hasMessage;
      const nextMessageId =
        updatedEntry.persistedMessageId ??
        (nextHasMessage === true ? buffered.messageId : undefined);
      const nextFrontier = updatedEntry.evidenceFrontier ?? buffered.evidenceFrontier;
      const proven =
        updatedEntry.provenPersisted ||
        nextHasMessage === true ||
        nextHasMessage === false;
      updatedEntry = {
        ...updatedEntry,
        ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
        ...(nextMessageId === undefined ? {} : {persistedMessageId: nextMessageId}),
        ...(nextFrontier === undefined ? {} : {evidenceFrontier: nextFrontier}),
        provenPersisted: proven,
      };
    }
  }

  // Join with an already-received FIFO persistedThrough watermark.
  if (
    view.persistedThrough !== undefined &&
    sequence <= view.persistedThrough &&
    view.persistedThroughFrontier !== undefined
  ) {
    updatedEntry = {
      ...updatedEntry,
      evidenceFrontier:
        updatedEntry.evidenceFrontier === undefined
          ? view.persistedThroughFrontier
          : Math.min(updatedEntry.evidenceFrontier, view.persistedThroughFrontier),
      provenPersisted: true,
    };
  } else if (
    view.steerClosed &&
    view.persistedThrough !== undefined &&
    sequence > view.persistedThrough &&
    !isEntryProvenPersisted(updatedEntry, view.persistedThrough)
  ) {
    // Confirmed closed queue + final watermark already proves this sequence is in the unsaved suffix.
    const remainingEntries = view.entries.filter((_, idx) => idx !== index);
    const nextView = pruneBufferedState({
      ...view,
      entries: remainingEntries,
      retiredDroppedLocalIds: [...view.retiredDroppedLocalIds, entry.localId],
    });
    return {
      state: updateView(state, nextView),
      matched: true,
      disposition: createDisposition(updatedEntry, 'dropped', {
        reason: 'queue_closed_unsaved_suffix',
      }),
    };
  }

  const nextEntries = view.entries.slice();
  nextEntries[index] = updatedEntry;
  const nextBuffered = {...view.bufferedMarkersBySequence};
  delete nextBuffered[sequence];
  const nextView = pruneBufferedState({
    ...view,
    entries: nextEntries,
    bufferedMarkersBySequence: nextBuffered,
  });
  return {state: updateView(state, nextView), matched: true};
}

/**
 * Retires an entry whose HTTP submission itself failed (before server acceptance),
 * unless it was already proven persisted by an SSE marker.
 */
export function failPendingInputRequest(
  state: PendingRunInputsState,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly localId: string;
    readonly reason?: string;
  },
): {readonly state: PendingRunInputsState; readonly disposition?: PendingInputDisposition} {
  const view = state.views[options.viewKey];
  if (view === undefined || view.attemptId !== options.attemptId) {
    return {state};
  }
  const index = view.entries.findIndex(entry => entry.localId === options.localId);
  if (index < 0) {
    return {state};
  }
  const entry = view.entries[index];
  if (isEntryProvenPersisted(entry, view.persistedThrough)) {
    return {state};
  }
  const remainingEntries = view.entries.filter((_, idx) => idx !== index);
  const nextView = pruneBufferedState({
    ...view,
    entries: remainingEntries,
    retiredDroppedLocalIds: [...view.retiredDroppedLocalIds, entry.localId],
  });
  return {
    state: updateView(state, nextView),
    disposition: createDisposition(entry, 'request_failed', {
      ...(options.reason === undefined ? {} : {reason: options.reason}),
    }),
  };
}

/**
 * Applies an SSE `input` acceptance marker to the owned initiating input slot.
 */
export function applyInputAcceptedMarker(
  state: PendingRunInputsState,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly event: RunInputAcceptedEvent;
    readonly frontier: number;
  },
): MarkerApplyResult {
  const turnId = nonemptyString(options.event.turn_id);
  const view = state.views[options.viewKey];
  if (!matchesOwnedView(view, options.attemptId, turnId)) {
    return {state, applied: false, legacyRefreshHint: false, dispositions: []};
  }
  const hasMessage =
    typeof options.event.has_message === 'boolean' ? options.event.has_message : undefined;
  const messageId =
    hasMessage === true ? nonemptyString(options.event.message_id) : undefined;
  const clientMessageId = isValidClientMessageId(options.event.client_message_id)
    ? options.event.client_message_id
    : undefined;

  const prevSlot = view.initiatingSlot;
  const nextHasMessage = prevSlot?.hasMessage ?? hasMessage;
  const nextMessageId =
    prevSlot?.messageId ?? (nextHasMessage === true ? messageId : undefined);
  const nextClientId = prevSlot?.clientMessageId ?? clientMessageId;
  const nextFrontier =
    prevSlot !== undefined &&
    (prevSlot.hasMessage === true || prevSlot.hasMessage === false)
      ? prevSlot.evidenceFrontier
      : options.frontier;

  const nextSlot: InitiatingAcceptanceSlot = {
    ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
    ...(nextMessageId === undefined ? {} : {messageId: nextMessageId}),
    ...(nextClientId === undefined ? {} : {clientMessageId: nextClientId}),
    evidenceFrontier: nextFrontier,
  };

  let nextEntries = view.entries;
  const initIdx = view.entries.findIndex(entry => entry.origin === 'initiating');
  if (initIdx >= 0) {
    const entry = view.entries[initIdx];
    const clientConflict =
      entry.clientMessageId !== undefined &&
      nextClientId !== undefined &&
      entry.clientMessageId !== nextClientId;
    if (!clientConflict && (nextHasMessage === true || nextHasMessage === false)) {
      const mergedHasMessage = entry.hasMessage ?? nextHasMessage;
      const mergedMessageId =
        entry.persistedMessageId ??
        (mergedHasMessage === true ? nextMessageId : undefined);
      const mergedFrontier = entry.evidenceFrontier ?? nextFrontier;
      const updated: PendingRunInputEntry = {
        ...entry,
        hasMessage: mergedHasMessage,
        ...(mergedMessageId === undefined ? {} : {persistedMessageId: mergedMessageId}),
        evidenceFrontier: mergedFrontier,
        provenPersisted: true,
      };
      const updatedEntries = view.entries.slice();
      updatedEntries[initIdx] = updated;
      nextEntries = updatedEntries;
    }
  }

  return {
    state: updateView(state, {
      ...view,
      initiatingSlot: nextSlot,
      entries: nextEntries,
    }),
    applied: true,
    legacyRefreshHint: false,
    dispositions: [],
  };
}

function applyWatermarkAndSteerMarker(
  view: ViewPendingInputsState,
  incomingPersistedThrough: number | undefined,
  marker: {
    readonly sequence?: number;
    readonly hasMessage?: boolean;
    readonly messageId?: string;
    readonly clientMessageId?: string;
  },
  frontier: number,
  markClosed: boolean,
): {nextView: ViewPendingInputsState; dispositions: readonly PendingInputDisposition[]} {
  const prevWatermark = view.persistedThrough;
  const nextPersistedThrough =
    incomingPersistedThrough === undefined
      ? prevWatermark
      : prevWatermark === undefined
        ? incomingPersistedThrough
        : Math.max(prevWatermark, incomingPersistedThrough);
  const watermarkAdvanced = nextPersistedThrough !== prevWatermark;
  const nextPersistedThroughFrontier = watermarkAdvanced
    ? frontier
    : view.persistedThroughFrontier;
  const nextClosed = view.steerClosed || markClosed;

  let nextEntries = view.entries.slice();
  const nextBuffered = {...view.bufferedMarkersBySequence};

  // Correlate marker to one matching active pending steer entry when unambiguous.
  const hasMarkerFacts =
    marker.sequence !== undefined ||
    marker.clientMessageId !== undefined ||
    marker.hasMessage !== undefined ||
    marker.messageId !== undefined;

  if (hasMarkerFacts) {
    let targetIndex = -1;
    if (marker.sequence !== undefined) {
      targetIndex = nextEntries.findIndex(
        entry => entry.origin === 'steer' && entry.sequence === marker.sequence,
      );
      if (targetIndex >= 0) {
        const candidate = nextEntries[targetIndex];
        if (
          candidate.clientMessageId !== undefined &&
          marker.clientMessageId !== undefined &&
          candidate.clientMessageId !== marker.clientMessageId
        ) {
          targetIndex = -1;
        }
      }
    }
    if (targetIndex < 0 && marker.clientMessageId !== undefined) {
      const matchingIndices: number[] = [];
      for (let i = 0; i < nextEntries.length; i += 1) {
        const entry = nextEntries[i];
        if (
          entry.origin === 'steer' &&
          entry.clientMessageId === marker.clientMessageId &&
          (marker.sequence === undefined || entry.sequence === undefined)
        ) {
          matchingIndices.push(i);
        }
      }
      if (matchingIndices.length === 1) {
        targetIndex = matchingIndices[0];
      }
    }

    if (targetIndex >= 0) {
      const entry = nextEntries[targetIndex];
      const nextSequence = entry.sequence ?? marker.sequence;
      const nextHasMessage = entry.hasMessage ?? marker.hasMessage;
      const nextMessageId =
        entry.persistedMessageId ??
        (nextHasMessage === true ? marker.messageId : undefined);
      const positiveEvidence = nextHasMessage === true || nextHasMessage === false;
      const nextEvidenceFrontier =
        entry.evidenceFrontier ?? (positiveEvidence ? frontier : undefined);
      nextEntries[targetIndex] = {
        ...entry,
        ...(nextSequence === undefined ? {} : {sequence: nextSequence}),
        ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
        ...(nextMessageId === undefined ? {} : {persistedMessageId: nextMessageId}),
        ...(nextEvidenceFrontier === undefined
          ? {}
          : {evidenceFrontier: nextEvidenceFrontier}),
        provenPersisted: entry.provenPersisted || positiveEvidence,
      };
    } else if (
      marker.sequence !== undefined &&
      nextEntries.some(entry => entry.origin === 'steer' && entry.sequence === undefined)
    ) {
      const prevBuffered = nextBuffered[marker.sequence];
      const nextHasMessage = prevBuffered?.hasMessage ?? marker.hasMessage;
      const nextMessageId =
        prevBuffered?.messageId ??
        (nextHasMessage === true ? marker.messageId : undefined);
      const nextClientId = prevBuffered?.clientMessageId ?? marker.clientMessageId;
      const nextFrontier = prevBuffered?.evidenceFrontier ?? frontier;
      nextBuffered[marker.sequence] = {
        sequence: marker.sequence,
        ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
        ...(nextMessageId === undefined ? {} : {messageId: nextMessageId}),
        ...(nextClientId === undefined ? {} : {clientMessageId: nextClientId}),
        evidenceFrontier: nextFrontier,
      };
    }
  }

  // Apply FIFO persistedThrough watermark to known-sequence entries without regressing earlier frontiers.
  if (nextPersistedThrough !== undefined && nextPersistedThroughFrontier !== undefined) {
    nextEntries = nextEntries.map(entry => {
      if (
        entry.origin === 'steer' &&
        entry.sequence !== undefined &&
        entry.sequence <= nextPersistedThrough
      ) {
        return {
          ...entry,
          evidenceFrontier: entry.evidenceFrontier ?? nextPersistedThroughFrontier,
          provenPersisted: true,
        };
      }
      return entry;
    });
  }

  // Confirmed closed queue + valid final persistedThrough retires known-sequence unsaved suffix.
  const dispositions: PendingInputDisposition[] = [];
  const nextRetiredDropped = [...view.retiredDroppedLocalIds];
  if (nextClosed && nextPersistedThrough !== undefined) {
    const kept: PendingRunInputEntry[] = [];
    for (const entry of nextEntries) {
      if (
        entry.origin === 'steer' &&
        entry.sequence !== undefined &&
        entry.sequence > nextPersistedThrough &&
        !isEntryProvenPersisted(entry, nextPersistedThrough)
      ) {
        nextRetiredDropped.push(entry.localId);
        dispositions.push(
          createDisposition(entry, 'dropped', {
            reason: 'queue_closed_unsaved_suffix',
          }),
        );
      } else {
        kept.push(entry);
      }
    }
    nextEntries = kept;
  }

  const nextView = pruneBufferedState({
    ...view,
    entries: nextEntries,
    ...(nextPersistedThrough === undefined
      ? {}
      : {persistedThrough: nextPersistedThrough}),
    ...(nextPersistedThroughFrontier === undefined
      ? {}
      : {persistedThroughFrontier: nextPersistedThroughFrontier}),
    steerClosed: nextClosed,
    bufferedMarkersBySequence: nextBuffered,
    retiredDroppedLocalIds: nextRetiredDropped,
  });
  return {nextView, dispositions};
}

/**
 * Applies an SSE `steer` notification. Legacy `steer` payloads without exact
 * correlation/watermark fields act as refresh hints only.
 */
export function applySteerMarker(
  state: PendingRunInputsState,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly event: RunSteerEvent;
    readonly frontier: number;
  },
): MarkerApplyResult {
  const turnId = nonemptyString(options.event.turn_id);
  const view = state.views[options.viewKey];
  if (!matchesOwnedView(view, options.attemptId, turnId)) {
    return {state, applied: false, legacyRefreshHint: false, dispositions: []};
  }
  const sequence = parseSteerSequence(options.event.sequence);
  const persistedThrough = parseNonnegativeSafeInteger(options.event.persisted_through);
  const clientMessageId = isValidClientMessageId(options.event.client_message_id)
    ? options.event.client_message_id
    : undefined;
  const hasMessage =
    typeof options.event.has_message === 'boolean' ? options.event.has_message : undefined;
  const messageId =
    hasMessage === true ? nonemptyString(options.event.message_id) : undefined;

  if (
    sequence === undefined &&
    persistedThrough === undefined &&
    clientMessageId === undefined &&
    hasMessage === undefined &&
    messageId === undefined
  ) {
    return {state, applied: false, legacyRefreshHint: true, dispositions: []};
  }

  const {nextView, dispositions} = applyWatermarkAndSteerMarker(
    view,
    persistedThrough,
    {
      ...(sequence === undefined ? {} : {sequence}),
      ...(hasMessage === undefined ? {} : {hasMessage}),
      ...(messageId === undefined ? {} : {messageId}),
      ...(clientMessageId === undefined ? {} : {clientMessageId}),
    },
    options.frontier,
    false,
  );
  return {
    state: updateView(state, nextView),
    applied: true,
    legacyRefreshHint: false,
    dispositions,
  };
}

/**
 * Applies an SSE `steer_state` watermark/closed/last replay notification.
 */
export function applySteerStateMarker(
  state: PendingRunInputsState,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly event: RunSteerStateEvent;
    readonly frontier: number;
  },
): MarkerApplyResult {
  const turnId = nonemptyString(options.event.turn_id);
  const view = state.views[options.viewKey];
  if (!matchesOwnedView(view, options.attemptId, turnId)) {
    return {state, applied: false, legacyRefreshHint: false, dispositions: []};
  }
  const persistedThrough = parseNonnegativeSafeInteger(options.event.persisted_through);
  const last = options.event.last;
  const lastSeq = parseSteerSequence(last?.sequence);
  const lastHasMessage =
    typeof last?.has_message === 'boolean' ? last.has_message : undefined;
  const lastMessageId =
    lastHasMessage === true ? nonemptyString(last?.message_id) : undefined;
  const lastClientId = isValidClientMessageId(last?.client_message_id)
    ? last?.client_message_id
    : undefined;

  const {nextView, dispositions} = applyWatermarkAndSteerMarker(
    view,
    persistedThrough,
    {
      ...(lastSeq === undefined ? {} : {sequence: lastSeq}),
      ...(lastHasMessage === undefined ? {} : {hasMessage: lastHasMessage}),
      ...(lastMessageId === undefined ? {} : {messageId: lastMessageId}),
      ...(lastClientId === undefined ? {} : {clientMessageId: lastClientId}),
    },
    options.frontier,
    options.event.closed === true,
  );
  return {
    state: updateView(state, nextView),
    applied: true,
    legacyRefreshHint: false,
    dispositions,
  };
}

/**
 * Correlates structured `steer_dropped` notifications within the same owned run,
 * preserving tri-state `write_failed` and never demoting proven persistence or
 * matching legacy raw `inputs` arrays by text.
 */
export function applySteerDroppedMarker(
  state: PendingRunInputsState,
  options: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly event: RunSteerDroppedEvent;
  },
): MarkerApplyResult {
  const turnId = nonemptyString(options.event.turn_id);
  const view = state.views[options.viewKey];
  if (!matchesOwnedView(view, options.attemptId, turnId)) {
    return {state, applied: false, legacyRefreshHint: false, dispositions: []};
  }
  if (!Array.isArray(options.event.messages)) {
    // Legacy `inputs`-only notification is a refresh hint only, never text authority.
    return {state, applied: false, legacyRefreshHint: true, dispositions: []};
  }

  let nextEntries = view.entries.slice();
  const nextDroppedBySeq = {...view.droppedBySequence};
  const nextRetiredDropped = [...view.retiredDroppedLocalIds];
  const dispositions: PendingInputDisposition[] = [];

  for (const rawSlot of options.event.messages) {
    const slotSeq = parseSteerSequence(rawSlot?.sequence);
    const slotClientId = isValidClientMessageId(rawSlot?.client_message_id)
      ? rawSlot.client_message_id
      : undefined;
    const writeFailed =
      typeof rawSlot?.write_failed === 'boolean' ? rawSlot.write_failed : undefined;

    if (slotSeq === undefined && slotClientId === undefined) {
      continue;
    }

    let matchIndex = -1;
    if (slotSeq !== undefined) {
      matchIndex = nextEntries.findIndex(
        entry => entry.origin === 'steer' && entry.sequence === slotSeq,
      );
      if (matchIndex >= 0) {
        const candidate = nextEntries[matchIndex];
        if (
          candidate.clientMessageId !== undefined &&
          slotClientId !== undefined &&
          candidate.clientMessageId !== slotClientId
        ) {
          matchIndex = -1;
        }
      }
    }
    if (matchIndex < 0 && slotClientId !== undefined) {
      const candidates: number[] = [];
      for (let i = 0; i < nextEntries.length; i += 1) {
        const entry = nextEntries[i];
        if (
          entry.origin === 'steer' &&
          entry.clientMessageId === slotClientId &&
          (slotSeq === undefined || entry.sequence === undefined)
        ) {
          candidates.push(i);
        }
      }
      if (candidates.length === 1) {
        matchIndex = candidates[0];
      }
    }

    if (matchIndex >= 0) {
      const matched = nextEntries[matchIndex];
      if (isEntryProvenPersisted(matched, view.persistedThrough)) {
        // Never demote proven persistence on weaker/reordered evidence.
        continue;
      }
      nextEntries.splice(matchIndex, 1);
      nextRetiredDropped.push(matched.localId);
      const outcome: PendingInputOutcome =
        writeFailed === true ? 'write_failed' : 'dropped';
      dispositions.push(
        createDisposition(matched, outcome, {
          ...(writeFailed === undefined ? {} : {writeFailed}),
        }),
      );
      continue;
    }

    // If HTTP 202 has not delivered `sequence` yet, remember the drop marker for unknown-sequence entries.
    if (
      slotSeq !== undefined &&
      !(view.persistedThrough !== undefined && slotSeq <= view.persistedThrough) &&
      nextEntries.some(entry => entry.origin === 'steer' && entry.sequence === undefined)
    ) {
      nextDroppedBySeq[slotSeq] = {
        sequence: slotSeq,
        ...(slotClientId === undefined ? {} : {clientMessageId: slotClientId}),
        ...(writeFailed === undefined ? {} : {writeFailed}),
      };
    }
  }

  const nextView = pruneBufferedState({
    ...view,
    entries: nextEntries,
    droppedBySequence: nextDroppedBySeq,
    retiredDroppedLocalIds: nextRetiredDropped,
  });

  return {
    state: updateView(state, nextView),
    applied: true,
    legacyRefreshHint: false,
    dispositions,
  };
}

/**
 * Reconciles a canonical snapshot against outstanding pending overlays for `viewKey`.
 * Pre-marker, stale, 304, or cross-attempt snapshots cannot retire pending entries.
 */
export function reconcilePendingInputs(
  state: PendingRunInputsState,
  input: ReconcileSnapshotInput,
): ReconcilePendingInputsResult {
  const view = state.views[input.viewKey];
  if (view === undefined || view.entries.length === 0) {
    return {
      state,
      messages: input.canonicalMessages,
      retiredLocalIds: [],
      remainingCount: 0,
    };
  }

  if (
    !input.isApplicableFullSnapshot ||
    (input.attemptId !== undefined && view.attemptId !== input.attemptId)
  ) {
    return {
      state,
      messages: mergeMessagesWithPending(input.canonicalMessages, view.entries),
      retiredLocalIds: [],
      remainingCount: view.entries.length,
    };
  }

  const entries = view.entries;
  const pendingCountByMessageId = new Map<string, number>();
  const pendingCountByClientId = new Map<string, number>();

  for (const entry of entries) {
    if (entry.persistedMessageId !== undefined) {
      pendingCountByMessageId.set(
        entry.persistedMessageId,
        (pendingCountByMessageId.get(entry.persistedMessageId) ?? 0) + 1,
      );
    }
    if (entry.clientMessageId !== undefined) {
      pendingCountByClientId.set(
        entry.clientMessageId,
        (pendingCountByClientId.get(entry.clientMessageId) ?? 0) + 1,
      );
    }
  }

  interface ParsedUserRow {
    readonly index: number;
    readonly id: string;
    readonly turnId?: string;
    readonly clientMessageId?: string;
    readonly kind?: string;
  }

  const userRows: ParsedUserRow[] = [];
  for (let i = 0; i < input.canonicalMessages.length; i += 1) {
    const row = input.canonicalMessages[i];
    if (row.sender !== 'user') {
      continue;
    }
    const ui = parseMessageUI(row.ui);
    userRows.push({
      index: i,
      id: row.id,
      ...(ui?.turnId === undefined ? {} : {turnId: ui.turnId}),
      ...(ui?.clientMessageId === undefined ? {} : {clientMessageId: ui.clientMessageId}),
      ...(ui?.kind === undefined ? {} : {kind: ui.kind}),
    });
  }

  const isRowCompatibleWithEntry = (
    row: ParsedUserRow,
    entry: PendingRunInputEntry,
  ): boolean => {
    const ownedTurnId = entry.turnId ?? view.turnId;
    if (row.turnId !== undefined && ownedTurnId !== undefined && row.turnId !== ownedTurnId) {
      return false;
    }
    if (kindContradictsOrigin(row.kind, entry.origin)) {
      return false;
    }
    return true;
  };

  // Count eligible canonical rows per clientMessageId for ambiguity detection.
  // Because initiating vs steer kinds differ, check per entry eligibility carefully.
  const consumedRowIndices = new Set<number>();
  const retiredLocalIds: string[] = [];
  const remaining: PendingRunInputEntry[] = [];

  for (const entry of entries) {
    let matchedRowIndex = -1;

    // 1. Exact persistedMessageId match (usable even when UI metadata is off/corrupt).
    if (
      entry.persistedMessageId !== undefined &&
      pendingCountByMessageId.get(entry.persistedMessageId) === 1
    ) {
      const candidates = userRows.filter(
        row =>
          !consumedRowIndices.has(row.index) &&
          row.id === entry.persistedMessageId &&
          isRowCompatibleWithEntry(row, entry),
      );
      if (candidates.length === 1) {
        matchedRowIndex = candidates[0].index;
      }
    }

    // 2. Unambiguous ui.clientMessageId match within the same owned run/view.
    if (
      matchedRowIndex < 0 &&
      entry.clientMessageId !== undefined &&
      pendingCountByClientId.get(entry.clientMessageId) === 1
    ) {
      const candidates = userRows.filter(
        row =>
          !consumedRowIndices.has(row.index) &&
          row.clientMessageId === entry.clientMessageId &&
          isRowCompatibleWithEntry(row, entry),
      );
      if (candidates.length === 1) {
        matchedRowIndex = candidates[0].index;
      }
    }

    if (matchedRowIndex >= 0) {
      consumedRowIndices.add(matchedRowIndex);
      retiredLocalIds.push(entry.localId);
      continue;
    }

    // 3. Absent-row causal retirement (paged/compacted/no-visible-user) requires
    //    positive append evidence AND an applicable full snapshot begun after it.
    const hasPositiveAppendEvidence =
      (entry.hasMessage === true || entry.hasMessage === false) &&
      entry.evidenceFrontier !== undefined &&
      input.snapshotCapturedFrontier >= entry.evidenceFrontier;

    const coveredByOwnedWatermark =
      entry.origin === 'steer' &&
      entry.sequence !== undefined &&
      view.persistedThrough !== undefined &&
      entry.sequence <= view.persistedThrough &&
      view.persistedThroughFrontier !== undefined &&
      input.snapshotCapturedFrontier >= view.persistedThroughFrontier;

    if (hasPositiveAppendEvidence || coveredByOwnedWatermark) {
      retiredLocalIds.push(entry.localId);
      continue;
    }

    remaining.push(entry);
  }

  if (retiredLocalIds.length === 0) {
    return {
      state,
      messages: mergeMessagesWithPending(input.canonicalMessages, remaining),
      retiredLocalIds: [],
      remainingCount: remaining.length,
    };
  }

  const nextView = pruneBufferedState({
    ...view,
    entries: remaining,
  });

  return {
    state: updateView(state, nextView),
    messages: mergeMessagesWithPending(input.canonicalMessages, remaining),
    retiredLocalIds,
    remainingCount: remaining.length,
  };
}
