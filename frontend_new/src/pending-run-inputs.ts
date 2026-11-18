/**
 * @file pending-run-inputs.ts
 * @input Owned initiating/steering input overlays, late HTTP 202 enqueue sequences, SSE input/steer/steer_state/steer_dropped markers, and canonical snapshots
 * @output Reconciled message lists, updated compact pending overlays, and explicit dropped/failed input dispositions
 * @position Step 14 pure pending-input reconciliation & causal overlay state (consumed by Step 16 App submit/steer/SSE integration)
 *
 * Preconditions & contracts for Step 16 consumers:
 * - Creation-only local action contract: `enqueuePendingInitiatingInput` and
 *   `enqueuePendingSteerInput` must be called at most once per unique local user action on
 *   initial submission/steer. HTTP 202/error and SSE/replay handlers only update or remove
 *   existing active entries and never create entries, so late/replayed callbacks for retired
 *   local IDs remain no-ops without retaining an archive of past retired IDs.
 * - Outstanding-work-bounded bookkeeping: only active overlays and compact monotonic progress
 *   are retained. Unassigned sequence candidate buffers (`bufferedMarkersBySequence` and
 *   `droppedBySequence`) are bounded strictly by `2 * K` where `K` is the number of currently
 *   outstanding unknown-sequence steer entries, evicting oldest/lowest candidates conservatively
 *   without inventing saved/dropped evidence, and cleared immediately when `K === 0`. Call
 *   `beginPendingRunAttempt` on submit/attach and `clearPendingInputsForView` on reset/dispose.
 * - `recordSteerEnqueued` records enqueue sequence ONLY (positive safe integer `1..MAX_SAFE_INTEGER`,
 *   never fabricating `0` for initiating inputs or invalid sequences), joining with earlier SSE
 *   `steer` / `steer_state` / `steer_dropped` frames by attaching sequence and non-conflicting
 *   positive append evidence/watermark before evaluating buffered negative drops or closed suffixes.
 * - `evidenceFrontier` is associated strictly with the first actual positive append evidence
 *   (`has_message: true | false` or covering `persisted_through`), never an identity-only frame.
 * - Confirmed final closure (`finalClosedPersistedThrough`) requires a paired notification with
 *   both `closed: true` and a valid nonnegative safe-integer `persisted_through` (including `0`).
 *   An earlier open watermark merged with a watermark-less `closed: true` leaves the suffix
 *   unresolved until a paired final state or explicit drop arrives.
 * - Canonical row matching requires explicit owned-turn binding (`bindPendingRunTurnId`) before
 *   client-token-only retirement; reserves uniquely causally owned `persistedMessageId` rows first
 *   (usable even with missing/corrupt UI unless `ui.turnId`/`ui.kind` conflicts) so token matches
 *   cannot steal exact-ID rows in any pending-entry order; and rejects 1-to-many / many-to-1
 *   ambiguity. Text, timestamps, and last-user positions are never used to match or deduplicate.
 */

import type {MessageRecord} from './app-types.ts';
import {
  isValidClientMessageId,
  parseMessageUI,
  parseMessageSettings,
  parseNonnegativeSafeInteger,
  parseSteerSequence,
  type RunInputAcceptedEvent,
  type RunSteerDroppedEvent,
  type RunSteerEvent,
  type RunSteerStateEvent,
  type WebUiMessageSettings,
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
  readonly evidenceFrontier?: number;
  /**
   * The complete prepared-primary settings of the first compatible exact acceptance (`has_message: true`
   * with the persisted `message_id`). Absent when that acceptance carried none; a later replay never
   * fills it.
   */
  readonly settings?: WebUiMessageSettings;
  /**
   * Set once the settings decision (including "none") was made. This is separate from the merged
   * identity evidence above: a marker whose identity contradicts the slot does not decide.
   */
  readonly settingsDecided?: boolean;
}

export interface CompactSteerMarker {
  readonly sequence: number;
  readonly hasMessage?: boolean;
  readonly messageId?: string;
  readonly clientMessageId?: string;
  readonly evidenceFrontier?: number;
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
  readonly finalClosedPersistedThrough?: number;
  readonly bufferedMarkersBySequence: Readonly<Record<number, CompactSteerMarker>>;
  readonly droppedBySequence: Readonly<Record<number, CompactDropMarker>>;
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
  /** Set once, when an already-enqueued initiating overlay first gains the accepted settings. */
  readonly settingsPatch?: {readonly localId: string; readonly settings: WebUiMessageSettings};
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

function copySettings(settings: WebUiMessageSettings): WebUiMessageSettings {
  return {
    ...settings,
    ...(settings.reasoning === undefined ? {} : {reasoning: {...settings.reasoning}}),
  };
}

/** The complete prepared-primary settings a marker carries, or undefined for anything else. */
function admittedPrimarySettings(
  settings: WebUiMessageSettings | undefined,
): WebUiMessageSettings | undefined {
  const parsed = parseMessageSettings(settings, true);
  return parsed?.scope === 'prepared_primary' &&
    parsed.provider !== undefined &&
    parsed.model !== undefined
    ? parsed
    : undefined;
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

function pruneSequenceMap<T extends {readonly sequence: number}>(
  map: Readonly<Record<number, T>>,
  maxEntries: number,
): Readonly<Record<number, T>> {
  const keys = Object.keys(map);
  if (maxEntries <= 0) {
    return keys.length === 0 ? map : {};
  }
  if (keys.length <= maxEntries) {
    return map;
  }
  // Evict lowest/oldest unassigned sequence candidates conservatively without inventing outcomes.
  const sortedSeqs = keys.map(Number).sort((a, b) => a - b);
  const keepStart = sortedSeqs.length - maxEntries;
  const trimmed: Record<number, T> = {};
  for (let i = keepStart; i < sortedSeqs.length; i += 1) {
    const seq = sortedSeqs[i];
    trimmed[seq] = map[seq];
  }
  return trimmed;
}

function pruneBufferedState(view: ViewPendingInputsState): ViewPendingInputsState {
  let unknownSequenceSteerCount = 0;
  for (const entry of view.entries) {
    if (entry.origin === 'steer' && entry.sequence === undefined) {
      unknownSequenceSteerCount += 1;
    }
  }
  const maxCandidates = unknownSequenceSteerCount * 2;
  const nextBuffered = pruneSequenceMap(view.bufferedMarkersBySequence, maxCandidates);
  const nextDropped = pruneSequenceMap(view.droppedBySequence, maxCandidates);
  if (
    nextBuffered === view.bufferedMarkersBySequence &&
    nextDropped === view.droppedBySequence
  ) {
    return view;
  }
  return {
    ...view,
    bufferedMarkersBySequence: nextBuffered,
    droppedBySequence: nextDropped,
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
  if (view.entries.some(entry => entry.localId === options.localId)) {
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
        ...(slot.hasMessage === true && slot.messageId !== undefined && slot.settings !== undefined
          ? {message: {...clonedMessage, settings: copySettings(slot.settings)}}
          : {}),
        hasMessage: slot.hasMessage,
        ...(slot.messageId === undefined ? {} : {persistedMessageId: slot.messageId}),
        ...(slot.evidenceFrontier === undefined
          ? {}
          : {evidenceFrontier: slot.evidenceFrontier}),
        provenPersisted: true,
      };
    }
  }

  return updateView(state, {
    ...view,
    entries: [...view.entries, nextEntry],
  });
}

/**
 * Creation-only operation: registers the initiating input overlay once per unique local action.
 * Never call from HTTP 202/error or SSE/replay handlers.
 */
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

/**
 * Creation-only operation: registers a steering input overlay once per unique local action.
 * Never call from HTTP 202/error or SSE/replay handlers.
 */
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

  // 1. Form candidate with the assigned sequence and all non-conflicting positive evidence first.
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
      const hasPositiveEvidence = nextHasMessage === true || nextHasMessage === false;
      const nextFrontier =
        updatedEntry.evidenceFrontier ??
        (hasPositiveEvidence ? buffered.evidenceFrontier : undefined);
      const proven = updatedEntry.provenPersisted || hasPositiveEvidence;
      updatedEntry = {
        ...updatedEntry,
        ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
        ...(nextMessageId === undefined ? {} : {persistedMessageId: nextMessageId}),
        ...(nextFrontier === undefined ? {} : {evidenceFrontier: nextFrontier}),
        provenPersisted: proven,
      };
    }
  }

  // Join with an already-received owned FIFO persistedThrough watermark.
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
  }

  const nextBuffered = {...view.bufferedMarkersBySequence};
  delete nextBuffered[sequence];
  const nextDroppedBySeq = {...view.droppedBySequence};
  const provenPersisted = isEntryProvenPersisted(updatedEntry, view.persistedThrough);

  // 2. Evaluate negative evidence only after stronger positive/watermark proof has been joined.
  const priorDrop = view.droppedBySequence[sequence];
  if (priorDrop !== undefined) {
    const dropClientConflict =
      updatedEntry.clientMessageId !== undefined &&
      priorDrop.clientMessageId !== undefined &&
      updatedEntry.clientMessageId !== priorDrop.clientMessageId;
    if (!dropClientConflict) {
      delete nextDroppedBySeq[sequence];
      if (!provenPersisted) {
        const remainingEntries = view.entries.filter((_, idx) => idx !== index);
        const outcome: PendingInputOutcome =
          priorDrop.writeFailed === true ? 'write_failed' : 'dropped';
        const nextView = pruneBufferedState({
          ...view,
          entries: remainingEntries,
          bufferedMarkersBySequence: nextBuffered,
          droppedBySequence: nextDroppedBySeq,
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
  }

  // Paired closed queue + valid final watermark proves this sequence is in the unsaved suffix.
  if (
    !provenPersisted &&
    view.finalClosedPersistedThrough !== undefined &&
    sequence > view.finalClosedPersistedThrough
  ) {
    const remainingEntries = view.entries.filter((_, idx) => idx !== index);
    const nextView = pruneBufferedState({
      ...view,
      entries: remainingEntries,
      bufferedMarkersBySequence: nextBuffered,
      droppedBySequence: nextDroppedBySeq,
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
  const nextView = pruneBufferedState({
    ...view,
    entries: nextEntries,
    bufferedMarkersBySequence: nextBuffered,
    droppedBySequence: nextDroppedBySeq,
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
  const prevHasPositive =
    prevSlot !== undefined &&
    (prevSlot.hasMessage === true || prevSlot.hasMessage === false);
  const nextHasPositive = nextHasMessage === true || nextHasMessage === false;
  const nextFrontier = prevHasPositive
    ? prevSlot.evidenceFrontier
    : nextHasPositive
      ? options.frontier
      : undefined;

  // The settings decision is made once, by the first marker that itself proves the exact visible row
  // (`has_message: true` plus `message_id`) and is compatible with what is already known: the slot's
  // persisted identity, the entry's persisted identity, and any known client identity. A marker that
  // contradicts that evidence does not decide; a later fully compatible marker for the row may.
  const initiatingEntry = view.entries.find(entry => entry.origin === 'initiating');
  const clientContradicts = (known: string | undefined, other: string | undefined): boolean =>
    known !== undefined && other !== undefined && known !== other;
  const decidesSettings =
    prevSlot?.settingsDecided !== true &&
    hasMessage === true &&
    messageId !== undefined &&
    nextHasMessage === true &&
    nextMessageId === messageId &&
    !clientContradicts(prevSlot?.clientMessageId, clientMessageId) &&
    !clientContradicts(initiatingEntry?.clientMessageId, clientMessageId) &&
    !clientContradicts(initiatingEntry?.clientMessageId, nextClientId) &&
    (initiatingEntry?.persistedMessageId === undefined ||
      initiatingEntry.persistedMessageId === messageId);
  const incomingSettings = decidesSettings
    ? admittedPrimarySettings(options.event.settings)
    : undefined;
  const nextSettings = prevSlot?.settings ?? incomingSettings;
  const nextSettingsDecided = prevSlot?.settingsDecided === true || decidesSettings;

  const nextSlot: InitiatingAcceptanceSlot = {
    ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
    ...(nextMessageId === undefined ? {} : {messageId: nextMessageId}),
    ...(nextClientId === undefined ? {} : {clientMessageId: nextClientId}),
    ...(nextFrontier === undefined ? {} : {evidenceFrontier: nextFrontier}),
    ...(nextSettings === undefined ? {} : {settings: nextSettings}),
    ...(nextSettingsDecided ? {settingsDecided: true} : {}),
  };

  let nextEntries = view.entries;
  let settingsPatch: MarkerApplyResult['settingsPatch'];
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
      const gainedSettings =
        incomingSettings !== undefined &&
        entry.message.settings === undefined &&
        (entry.persistedMessageId === undefined || entry.persistedMessageId === messageId)
          ? copySettings(incomingSettings)
          : undefined;
      const updated: PendingRunInputEntry = {
        ...entry,
        ...(gainedSettings === undefined
          ? {}
          : {message: {...entry.message, settings: gainedSettings}}),
        hasMessage: mergedHasMessage,
        ...(mergedMessageId === undefined ? {} : {persistedMessageId: mergedMessageId}),
        ...(mergedFrontier === undefined ? {} : {evidenceFrontier: mergedFrontier}),
        provenPersisted: true,
      };
      const updatedEntries = view.entries.slice();
      updatedEntries[initIdx] = updated;
      nextEntries = updatedEntries;
      if (gainedSettings !== undefined) {
        settingsPatch = {localId: entry.localId, settings: copySettings(gainedSettings)};
      }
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
    ...(settingsPatch === undefined ? {} : {settingsPatch}),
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
  const nextFinalClosedPersistedThrough =
    markClosed && incomingPersistedThrough !== undefined
      ? view.finalClosedPersistedThrough === undefined
        ? incomingPersistedThrough
        : Math.max(view.finalClosedPersistedThrough, incomingPersistedThrough)
      : view.finalClosedPersistedThrough;

  let nextEntries = view.entries.slice();
  const nextBuffered = {...view.bufferedMarkersBySequence};
  const nextDroppedBySeq = {...view.droppedBySequence};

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
      const clientConflict =
        prevBuffered?.clientMessageId !== undefined &&
        marker.clientMessageId !== undefined &&
        prevBuffered.clientMessageId !== marker.clientMessageId;
      if (!clientConflict) {
        const prevHasPositive =
          prevBuffered?.hasMessage === true || prevBuffered?.hasMessage === false;
        const nextHasMessage = prevBuffered?.hasMessage ?? marker.hasMessage;
        const nextMessageId =
          prevBuffered?.messageId ??
          (nextHasMessage === true ? marker.messageId : undefined);
        const nextClientId = prevBuffered?.clientMessageId ?? marker.clientMessageId;
        const nextHasPositive = nextHasMessage === true || nextHasMessage === false;
        const nextFrontier = prevHasPositive
          ? prevBuffered?.evidenceFrontier
          : nextHasPositive
            ? frontier
            : undefined;
        const redundantWatermarkOnly =
          nextPersistedThrough !== undefined &&
          marker.sequence <= nextPersistedThrough &&
          nextMessageId === undefined &&
          nextClientId === undefined;
        if (!redundantWatermarkOnly) {
          nextBuffered[marker.sequence] = {
            sequence: marker.sequence,
            ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
            ...(nextMessageId === undefined ? {} : {messageId: nextMessageId}),
            ...(nextClientId === undefined ? {} : {clientMessageId: nextClientId}),
            ...(nextFrontier === undefined ? {} : {evidenceFrontier: nextFrontier}),
          };
        }
      }
    }
  }

  // Prune obsolete buffered drops covered by durable prefix proof or non-conflicting positive marker.
  if (nextPersistedThrough !== undefined) {
    for (const seqKey of Object.keys(nextDroppedBySeq)) {
      if (Number(seqKey) <= nextPersistedThrough) {
        delete nextDroppedBySeq[Number(seqKey)];
      }
    }
  }
  if (
    marker.sequence !== undefined &&
    (marker.hasMessage === true || marker.hasMessage === false)
  ) {
    const bufferedDrop = nextDroppedBySeq[marker.sequence];
    if (bufferedDrop !== undefined) {
      const dropClientConflict =
        marker.clientMessageId !== undefined &&
        bufferedDrop.clientMessageId !== undefined &&
        marker.clientMessageId !== bufferedDrop.clientMessageId;
      if (!dropClientConflict) {
        delete nextDroppedBySeq[marker.sequence];
      }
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

  // Paired closed queue + valid final persistedThrough retires known-sequence unsaved suffix.
  const dispositions: PendingInputDisposition[] = [];
  if (nextFinalClosedPersistedThrough !== undefined) {
    const kept: PendingRunInputEntry[] = [];
    for (const entry of nextEntries) {
      if (
        entry.origin === 'steer' &&
        entry.sequence !== undefined &&
        entry.sequence > nextFinalClosedPersistedThrough &&
        !isEntryProvenPersisted(entry, nextPersistedThrough)
      ) {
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
    ...(nextFinalClosedPersistedThrough === undefined
      ? {}
      : {finalClosedPersistedThrough: nextFinalClosedPersistedThrough}),
    bufferedMarkersBySequence: nextBuffered,
    droppedBySequence: nextDroppedBySeq,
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
  const dispositions: PendingInputDisposition[] = [];

  const hasStrongerPositiveProofForSequence = (
    seq: number,
    entryClientId?: string,
    slotClientId?: string,
  ): boolean => {
    if (view.persistedThrough !== undefined && seq <= view.persistedThrough) {
      return true;
    }
    const buffered = view.bufferedMarkersBySequence[seq];
    if (buffered === undefined) {
      return false;
    }
    if (buffered.hasMessage !== true && buffered.hasMessage !== false) {
      return false;
    }
    if (
      buffered.clientMessageId !== undefined &&
      ((entryClientId !== undefined && buffered.clientMessageId !== entryClientId) ||
        (slotClientId !== undefined && buffered.clientMessageId !== slotClientId))
    ) {
      return false;
    }
    return true;
  };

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
      if (
        isEntryProvenPersisted(matched, view.persistedThrough) ||
        (slotSeq !== undefined &&
          hasStrongerPositiveProofForSequence(
            slotSeq,
            matched.clientMessageId,
            slotClientId,
          ))
      ) {
        // Never demote proven persistence on weaker/reordered evidence.
        continue;
      }
      nextEntries.splice(matchIndex, 1);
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
      !hasStrongerPositiveProofForSequence(slotSeq, undefined, slotClientId) &&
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

  const isExactIdRowCompatible = (
    row: ParsedUserRow,
    entry: PendingRunInputEntry,
  ): boolean => {
    const ownedTurnId = entry.turnId ?? view.turnId;
    if (row.turnId !== undefined) {
      if (ownedTurnId === undefined || row.turnId !== ownedTurnId) {
        return false;
      }
    }
    if (kindContradictsOrigin(row.kind, entry.origin)) {
      return false;
    }
    return true;
  };

  const isTokenRowCompatible = (
    row: ParsedUserRow,
    entry: PendingRunInputEntry,
  ): boolean => {
    // Require explicit owned-turn binding before client-token-only canonical retirement.
    const ownedTurnId = entry.turnId ?? view.turnId;
    if (ownedTurnId === undefined) {
      return false;
    }
    if (row.turnId !== undefined && row.turnId !== ownedTurnId) {
      return false;
    }
    if (kindContradictsOrigin(row.kind, entry.origin)) {
      return false;
    }
    return true;
  };

  // Phase 1: Reserve uniquely causally owned exact persistedMessageId rows first
  // (order-independent across pending entries; prevents token theft under missing/corrupt UI).
  const exactCandidatesByEntryIdx = new Map<number, readonly ParsedUserRow[]>();
  const exactRowClaimCounts = new Map<number, number>();
  const pendingCountByMessageId = new Map<string, number>();

  for (let entryIdx = 0; entryIdx < entries.length; entryIdx += 1) {
    const entry = entries[entryIdx];
    if (entry.persistedMessageId === undefined) {
      continue;
    }
    pendingCountByMessageId.set(
      entry.persistedMessageId,
      (pendingCountByMessageId.get(entry.persistedMessageId) ?? 0) + 1,
    );
    const candidates = userRows.filter(
      row => row.id === entry.persistedMessageId && isExactIdRowCompatible(row, entry),
    );
    exactCandidatesByEntryIdx.set(entryIdx, candidates);
    for (const row of candidates) {
      exactRowClaimCounts.set(row.index, (exactRowClaimCounts.get(row.index) ?? 0) + 1);
    }
  }

  const matchedEntryIndices = new Set<number>();
  const reservedRowIndices = new Set<number>();

  for (const [entryIdx, candidates] of exactCandidatesByEntryIdx.entries()) {
    const entry = entries[entryIdx];
    if (
      candidates.length === 1 &&
      pendingCountByMessageId.get(entry.persistedMessageId!) === 1 &&
      exactRowClaimCounts.get(candidates[0].index) === 1
    ) {
      matchedEntryIndices.add(entryIdx);
      reservedRowIndices.add(candidates[0].index);
    }
  }
  for (const rowIdx of exactRowClaimCounts.keys()) {
    reservedRowIndices.add(rowIdx);
  }

  // Phase 2: Allow globally unambiguous, non-conflicting clientMessageId matches on remaining entries.
  const pendingCountByClientId = new Map<string, number>();
  for (let entryIdx = 0; entryIdx < entries.length; entryIdx += 1) {
    if (matchedEntryIndices.has(entryIdx)) {
      continue;
    }
    const entry = entries[entryIdx];
    if (entry.clientMessageId !== undefined) {
      pendingCountByClientId.set(
        entry.clientMessageId,
        (pendingCountByClientId.get(entry.clientMessageId) ?? 0) + 1,
      );
    }
  }

  const tokenCandidatesByEntryIdx = new Map<number, readonly ParsedUserRow[]>();
  const tokenRowClaimCounts = new Map<number, number>();

  for (let entryIdx = 0; entryIdx < entries.length; entryIdx += 1) {
    if (matchedEntryIndices.has(entryIdx)) {
      continue;
    }
    const entry = entries[entryIdx];
    if (entry.persistedMessageId !== undefined || entry.clientMessageId === undefined) {
      continue;
    }
    const candidates = userRows.filter(
      row =>
        !reservedRowIndices.has(row.index) &&
        row.clientMessageId === entry.clientMessageId &&
        isTokenRowCompatible(row, entry),
    );
    tokenCandidatesByEntryIdx.set(entryIdx, candidates);
    for (const row of candidates) {
      tokenRowClaimCounts.set(row.index, (tokenRowClaimCounts.get(row.index) ?? 0) + 1);
    }
  }

  for (const [entryIdx, candidates] of tokenCandidatesByEntryIdx.entries()) {
    const entry = entries[entryIdx];
    if (
      candidates.length === 1 &&
      pendingCountByClientId.get(entry.clientMessageId!) === 1 &&
      tokenRowClaimCounts.get(candidates[0].index) === 1
    ) {
      matchedEntryIndices.add(entryIdx);
      reservedRowIndices.add(candidates[0].index);
    }
  }

  // Phase 3: Emit retired IDs and apply absent-row causal retirement for remaining entries.
  const retiredLocalIds: string[] = [];
  const remaining: PendingRunInputEntry[] = [];

  for (let entryIdx = 0; entryIdx < entries.length; entryIdx += 1) {
    const entry = entries[entryIdx];
    if (matchedEntryIndices.has(entryIdx)) {
      retiredLocalIds.push(entry.localId);
      continue;
    }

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
