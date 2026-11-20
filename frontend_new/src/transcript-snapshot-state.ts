/**
 * @file transcript-snapshot-state.ts
 * @input Per-view run lifecycle transitions, SSE accepted-input/steer markers, terminal outcomes, and snapshot request/response boundaries
 * @output Immutable per-view ownership/incarnation state, ABA-safe causal snapshot tickets, and terminal handoff gates
 * @position Step 14 pure causal snapshot & ownership state machine (consumed by Step 15/16 App lifecycle wiring)
 *
 * Preconditions & contracts for Step 15/16 consumers:
 * - State is scoped by `viewKey` (including profile) and protected by monotonic `incarnation`,
 *   `attemptId`, and `requestOrdinal` counters stored on `TranscriptSnapshotState`, preventing
 *   ABA reuse across submit/attach/replacement/reset/dispose cycles.
 * - Call `beginSnapshotRequest(state, viewKey)` synchronously BEFORE awaiting `fetchSession`
 *   and `ensureHistory`. Check `isSnapshotTicketCurrent(state, ticket)` after awaits, and call
 *   `applySnapshotSuccess(state, ticket)` only after a 200 OK full snapshot + history completes.
 * - 304 Not Modified, aborted, or errored fetches must call `completeSnapshotNonSuccess` and
 *   never manufacture frontier acknowledgment, hydration, or terminal handoff.
 * - Whenever `needsUnconditionalSnapshot(state, viewKey)` is `true` (or an event returns
 *   `clearEtag: true`), the caller must clear the view's snapshot ETag before fetching so a
 *   pre-marker ETag cannot suppress the post-append/post-terminal snapshot.
 * - Server `turnId` must be bound explicitly via `bindRunTurnId(state, viewKey, attemptId, turnId)`
 *   when `onRun` arrives; markers never implicitly bind an unknown turnId.
 */

import {
  isValidClientMessageId,
  parseNonnegativeSafeInteger,
  parseSteerSequence,
  type RunInputAcceptedEvent,
  type RunSteerEvent,
  type RunSteerStateEvent,
  type SteerAppendMarker,
} from './message-annotations.ts';

export type RunAttemptKind = 'submit' | 'attach';

export type RunTerminalOutcome =
  | 'completed'
  | 'failed'
  | 'aborted'
  | 'disconnected'
  | 'unknown';

export type SnapshotStalenessReason =
  | 'disposed'
  | 'incarnation_mismatch'
  | 'generation_stale'
  | 'superseded_by_newer_request';

export interface InputAcceptanceProgress {
  readonly accepted: boolean;
  readonly hasMessage?: boolean;
  readonly messageId?: string;
  readonly clientMessageId?: string;
}

export interface SteerMarkerProgress {
  readonly hasMessage?: boolean;
  readonly messageId?: string;
  readonly clientMessageId?: string;
  readonly sequence?: number;
}

export interface SteerProgressState {
  readonly persistedThrough?: number;
  readonly highestSteerSequence?: number;
  readonly closed: boolean;
  readonly lastSteer?: SteerMarkerProgress;
}

export interface OwnedRunAttempt {
  readonly attemptId: number;
  readonly kind: RunAttemptKind;
  readonly turnId?: string;
  readonly input: InputAcceptanceProgress;
  readonly steer: SteerProgressState;
}

export interface TerminalBarrierState {
  readonly attemptId: number;
  readonly turnId?: string;
  readonly outcome: RunTerminalOutcome;
  readonly retainPartialContent: boolean;
  readonly terminalFrontier: number;
  readonly acknowledged: boolean;
  /**
   * Frontier at which actual server-end evidence for this attempt was recorded; absent while only a local
   * outcome (detach, cleanup, cancel-accepted stop, request failure) is known. Independent of `outcome`.
   */
  readonly serverEndFrontier?: number;
}

export interface ViewSnapshotState {
  readonly viewKey: string;
  readonly incarnation: number;
  readonly snapshotGeneration: number;
  readonly acceptanceFrontier: number;
  readonly acknowledgedFrontier: number;
  readonly latestRequestOrdinal: number;
  readonly lastAppliedRequestOrdinal: number;
  readonly activeAttempt?: OwnedRunAttempt;
  readonly lastTerminal?: TerminalBarrierState;
}

export interface TranscriptSnapshotState {
  readonly nextIncarnation: number;
  readonly nextAttemptId: number;
  readonly nextRequestOrdinal: number;
  readonly views: Readonly<Record<string, ViewSnapshotState>>;
}

export interface SnapshotRequestTicket {
  readonly viewKey: string;
  readonly incarnation: number;
  readonly requestOrdinal: number;
  readonly snapshotGeneration: number;
  readonly capturedFrontier: number;
  readonly attemptId?: number;
  readonly turnId?: string;
  readonly terminalBarrierFrontier?: number;
}

export interface BeginRunAttemptResult {
  readonly state: TranscriptSnapshotState;
  readonly viewKey: string;
  readonly incarnation: number;
  readonly attemptId: number;
  readonly clearEtag: boolean;
}

export interface BindRunTurnIdResult {
  readonly state: TranscriptSnapshotState;
  readonly bound: boolean;
  readonly changed: boolean;
}

export interface MarkerProgressResult {
  readonly state: TranscriptSnapshotState;
  readonly applied: boolean;
  readonly replayed: boolean;
  readonly legacy: boolean;
  readonly ignored: boolean;
  readonly frontier: number;
  readonly snapshotGeneration: number;
  readonly clearEtag: boolean;
  readonly requestRefresh: boolean;
  readonly persistedThrough?: number;
  readonly closed?: boolean;
}

export interface TerminalBarrierResult {
  readonly state: TranscriptSnapshotState;
  readonly applied: boolean;
  readonly ignored: boolean;
  readonly frontier: number;
  readonly snapshotGeneration: number;
  readonly clearEtag: boolean;
  readonly requestRefresh: boolean;
  readonly retainLivePartial: boolean;
}

export interface SnapshotTicketCheck {
  readonly current: boolean;
  readonly reason?: SnapshotStalenessReason;
}

export interface SnapshotApplyResult {
  readonly state: TranscriptSnapshotState;
  readonly applied: boolean;
  readonly reason?: SnapshotStalenessReason;
  readonly allowApply: boolean;
  readonly allowRememberEtag: boolean;
  readonly allowHydrate: boolean;
  readonly acknowledgedFrontier: number;
  readonly satisfiesTerminalBarrier: boolean;
  /** The request began after confirmed server end of the ticket's attempt (not merely after a local terminal). */
  readonly satisfiesServerEndBarrier: boolean;
  readonly canonicalHandoffEligible: boolean;
  readonly retainLivePartial: boolean;
}

export interface SnapshotNonSuccessResult {
  readonly state: TranscriptSnapshotState;
  readonly recorded: boolean;
  readonly allowApply: false;
  readonly allowRememberEtag: false;
  readonly allowHydrate: false;
  readonly satisfiesTerminalBarrier: false;
  readonly satisfiesServerEndBarrier: false;
  readonly canonicalHandoffEligible: false;
}

export const EMPTY_TRANSCRIPT_SNAPSHOT_STATE: TranscriptSnapshotState = {
  nextIncarnation: 1,
  nextAttemptId: 1,
  nextRequestOrdinal: 1,
  views: {},
};

function nonemptyString(value: unknown): string | undefined {
  return typeof value === 'string' && value.length > 0 ? value : undefined;
}

function defaultRetainPartial(
  outcome: RunTerminalOutcome,
  explicitRetainPartial: boolean | undefined,
): boolean {
  if (explicitRetainPartial !== undefined) {
    return explicitRetainPartial;
  }
  return outcome !== 'completed' && outcome !== 'failed' && outcome !== 'unknown';
}

function ensureView(
  state: TranscriptSnapshotState,
  viewKey: string,
): {state: TranscriptSnapshotState; view: ViewSnapshotState} {
  const existing = state.views[viewKey];
  if (existing !== undefined) {
    return {state, view: existing};
  }
  const incarnation = state.nextIncarnation;
  const view: ViewSnapshotState = {
    viewKey,
    incarnation,
    snapshotGeneration: 1,
    acceptanceFrontier: 0,
    acknowledgedFrontier: 0,
    latestRequestOrdinal: 0,
    lastAppliedRequestOrdinal: 0,
  };
  return {
    state: {
      ...state,
      nextIncarnation: incarnation + 1,
      views: {...state.views, [viewKey]: view},
    },
    view,
  };
}

function updateView(
  state: TranscriptSnapshotState,
  view: ViewSnapshotState,
): TranscriptSnapshotState {
  return {
    ...state,
    views: {...state.views, [view.viewKey]: view},
  };
}

function sanitizeSteerMarker(
  raw: SteerAppendMarker | undefined,
): SteerMarkerProgress | undefined {
  if (raw === undefined) {
    return undefined;
  }
  const hasMessage = typeof raw.has_message === 'boolean' ? raw.has_message : undefined;
  const messageId = hasMessage === true ? nonemptyString(raw.message_id) : undefined;
  const clientMessageId = isValidClientMessageId(raw.client_message_id)
    ? raw.client_message_id
    : undefined;
  const sequence = parseSteerSequence(raw.sequence);
  if (
    hasMessage === undefined &&
    messageId === undefined &&
    clientMessageId === undefined &&
    sequence === undefined
  ) {
    return undefined;
  }
  return {
    ...(hasMessage === undefined ? {} : {hasMessage}),
    ...(messageId === undefined ? {} : {messageId}),
    ...(clientMessageId === undefined ? {} : {clientMessageId}),
    ...(sequence === undefined ? {} : {sequence}),
  };
}

function mergeSteerMarker(
  prev: SteerMarkerProgress | undefined,
  prevHighestSeq: number | undefined,
  incoming: SteerMarkerProgress | undefined,
): {next: SteerMarkerProgress | undefined; highestSeq: number | undefined; changed: boolean} {
  if (incoming === undefined) {
    return {next: prev, highestSeq: prevHighestSeq, changed: false};
  }
  if (incoming.sequence !== undefined) {
    if (prevHighestSeq !== undefined && incoming.sequence < prevHighestSeq) {
      // Older replayed steer frame: never regress highest sequence or lastSteer.
      return {next: prev, highestSeq: prevHighestSeq, changed: false};
    }
    if (prevHighestSeq === undefined || incoming.sequence > prevHighestSeq) {
      return {next: incoming, highestSeq: incoming.sequence, changed: true};
    }
    // Same sequence: merge only newly learned non-conflicting fields.
    const nextHasMessage = prev?.hasMessage ?? incoming.hasMessage;
    const nextMessageId =
      prev?.messageId ?? (nextHasMessage === true ? incoming.messageId : undefined);
    const nextClientId = prev?.clientMessageId ?? incoming.clientMessageId;
    const changed =
      nextHasMessage !== prev?.hasMessage ||
      nextMessageId !== prev?.messageId ||
      nextClientId !== prev?.clientMessageId;
    if (!changed) {
      return {next: prev, highestSeq: prevHighestSeq, changed: false};
    }
    return {
      next: {
        sequence: incoming.sequence,
        ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
        ...(nextMessageId === undefined ? {} : {messageId: nextMessageId}),
        ...(nextClientId === undefined ? {} : {clientMessageId: nextClientId}),
      },
      highestSeq: prevHighestSeq,
      changed: true,
    };
  }

  // No sequence in incoming marker: compare against previous marker without sequence.
  if (prev === undefined) {
    return {next: incoming, highestSeq: prevHighestSeq, changed: true};
  }
  if (prev.sequence !== undefined) {
    // Do not overwrite a sequenced latest marker with an unsequenced older/subset frame.
    return {next: prev, highestSeq: prevHighestSeq, changed: false};
  }
  const sameOrSubset =
    (incoming.hasMessage === undefined || incoming.hasMessage === prev.hasMessage) &&
    (incoming.messageId === undefined || incoming.messageId === prev.messageId) &&
    (incoming.clientMessageId === undefined ||
      incoming.clientMessageId === prev.clientMessageId);
  if (sameOrSubset) {
    return {next: prev, highestSeq: prevHighestSeq, changed: false};
  }
  const canEnrichSame =
    (incoming.messageId === undefined ||
      prev.messageId === undefined ||
      incoming.messageId === prev.messageId) &&
    (incoming.clientMessageId === undefined ||
      prev.clientMessageId === undefined ||
      incoming.clientMessageId === prev.clientMessageId);
  if (canEnrichSame) {
    const nextHasMessage = prev.hasMessage ?? incoming.hasMessage;
    const nextMessageId =
      prev.messageId ?? (nextHasMessage === true ? incoming.messageId : undefined);
    const nextClientId = prev.clientMessageId ?? incoming.clientMessageId;
    const changed =
      nextHasMessage !== prev.hasMessage ||
      nextMessageId !== prev.messageId ||
      nextClientId !== prev.clientMessageId;
    if (!changed) {
      return {next: prev, highestSeq: prevHighestSeq, changed: false};
    }
    return {
      next: {
        ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
        ...(nextMessageId === undefined ? {} : {messageId: nextMessageId}),
        ...(nextClientId === undefined ? {} : {clientMessageId: nextClientId}),
      },
      highestSeq: prevHighestSeq,
      changed: true,
    };
  }
  // Distinct unsequenced marker (e.g. a different messageId or clientMessageId).
  return {next: incoming, highestSeq: prevHighestSeq, changed: true};
}

function matchesOwnedAttempt(
  view: ViewSnapshotState | undefined,
  attemptId: number,
  turnId: string | undefined,
): view is ViewSnapshotState & {readonly activeAttempt: OwnedRunAttempt} {
  if (view === undefined || view.activeAttempt === undefined) {
    return false;
  }
  if (view.activeAttempt.attemptId !== attemptId) {
    return false;
  }
  if (turnId === undefined || view.activeAttempt.turnId === undefined) {
    return false;
  }
  return view.activeAttempt.turnId === turnId;
}

function ignoredMarkerResult(
  state: TranscriptSnapshotState,
  view: ViewSnapshotState | undefined,
): MarkerProgressResult {
  return {
    state,
    applied: false,
    replayed: false,
    legacy: false,
    ignored: true,
    frontier: view?.acceptanceFrontier ?? 0,
    snapshotGeneration: view?.snapshotGeneration ?? 0,
    clearEtag: false,
    requestRefresh: false,
    ...(view?.activeAttempt?.steer.persistedThrough === undefined
      ? {}
      : {persistedThrough: view.activeAttempt.steer.persistedThrough}),
    ...(view?.activeAttempt === undefined
      ? {}
      : {closed: view.activeAttempt.steer.closed}),
  };
}

/**
 * Starts a new owned run attempt (submit or attach) for `viewKey`.
 * Always allocates a fresh `incarnation` and `attemptId` so prior in-flight
 * snapshots or callbacks from a replaced/previous run cannot mutate this attempt.
 */
export function beginRunAttempt(
  state: TranscriptSnapshotState,
  viewKey: string,
  options: {readonly kind: RunAttemptKind; readonly turnId?: string},
): BeginRunAttemptResult {
  const incarnation = state.nextIncarnation;
  const attemptId = state.nextAttemptId;
  const turnId = nonemptyString(options.turnId);
  const initialFrontier = options.kind === 'attach' ? 1 : 0;
  const view: ViewSnapshotState = {
    viewKey,
    incarnation,
    snapshotGeneration: 1,
    acceptanceFrontier: initialFrontier,
    acknowledgedFrontier: 0,
    latestRequestOrdinal: 0,
    lastAppliedRequestOrdinal: 0,
    activeAttempt: {
      attemptId,
      kind: options.kind,
      ...(turnId === undefined ? {} : {turnId}),
      input: {accepted: false},
      steer: {closed: false},
    },
  };
  return {
    state: {
      ...state,
      nextIncarnation: incarnation + 1,
      nextAttemptId: attemptId + 1,
      views: {...state.views, [viewKey]: view},
    },
    viewKey,
    incarnation,
    attemptId,
    clearEtag: options.kind === 'attach',
  };
}

/**
 * Explicitly binds a server `turnId` (for example from SSE `event: run`) to the
 * currently owned run attempt. Never infers ownership from text or client tokens.
 */
export function bindRunTurnId(
  state: TranscriptSnapshotState,
  viewKey: string,
  attemptId: number,
  turnId: string,
): BindRunTurnIdResult {
  const validTurnId = nonemptyString(turnId);
  const view = state.views[viewKey];
  if (
    validTurnId === undefined ||
    view === undefined ||
    view.activeAttempt === undefined ||
    view.activeAttempt.attemptId !== attemptId
  ) {
    return {state, bound: false, changed: false};
  }
  const existingTurnId = view.activeAttempt.turnId;
  if (existingTurnId === validTurnId) {
    return {state, bound: true, changed: false};
  }
  if (existingTurnId !== undefined && existingTurnId !== validTurnId) {
    return {state, bound: false, changed: false};
  }
  const nextView: ViewSnapshotState = {
    ...view,
    activeAttempt: {
      ...view.activeAttempt,
      turnId: validTurnId,
    },
  };
  return {
    state: updateView(state, nextView),
    bound: true,
    changed: true,
  };
}

/**
 * Resets a view's lifecycle (e.g. session reset), allocating a new `incarnation`
 * and invalidating all prior attempts, barriers, and snapshot tickets.
 */
export function resetView(
  state: TranscriptSnapshotState,
  viewKey: string,
): TranscriptSnapshotState {
  const incarnation = state.nextIncarnation;
  const view: ViewSnapshotState = {
    viewKey,
    incarnation,
    snapshotGeneration: 1,
    acceptanceFrontier: 0,
    acknowledgedFrontier: 0,
    latestRequestOrdinal: 0,
    lastAppliedRequestOrdinal: 0,
  };
  return {
    ...state,
    nextIncarnation: incarnation + 1,
    views: {...state.views, [viewKey]: view},
  };
}

/**
 * Disposes a closed view without retaining unbounded per-view records, while
 * keeping monotonic global counters so reopening the same `viewKey` cannot suffer ABA reuse.
 */
export function disposeView(
  state: TranscriptSnapshotState,
  viewKey: string,
): TranscriptSnapshotState {
  if (!Object.prototype.hasOwnProperty.call(state.views, viewKey)) {
    return state;
  }
  const remaining = {...state.views};
  delete remaining[viewKey];
  return {
    ...state,
    views: remaining,
  };
}

/**
 * Records an owned `input` accepted marker. Distinct acceptance/new exact evidence
 * advances the causal frontier and invalidates older tickets; identical or subset
 * replays are idempotent and do not starve an in-flight post-marker snapshot.
 */
export function noteAcceptedInput(
  state: TranscriptSnapshotState,
  viewKey: string,
  attemptId: number,
  event: RunInputAcceptedEvent,
): MarkerProgressResult {
  const turnId = nonemptyString(event.turn_id);
  const view = state.views[viewKey];
  if (!matchesOwnedAttempt(view, attemptId, turnId)) {
    return ignoredMarkerResult(state, view);
  }
  const prev = view.activeAttempt.input;
  const incomingHasMessage =
    typeof event.has_message === 'boolean' ? event.has_message : undefined;
  const incomingMessageId =
    incomingHasMessage === true ? nonemptyString(event.message_id) : undefined;
  const incomingClientId = isValidClientMessageId(event.client_message_id)
    ? event.client_message_id
    : undefined;

  const nextHasMessage = prev.hasMessage ?? incomingHasMessage;
  const nextMessageId =
    prev.messageId ?? (nextHasMessage === true ? incomingMessageId : undefined);
  const nextClientId = prev.clientMessageId ?? incomingClientId;

  const progressed =
    !prev.accepted ||
    nextHasMessage !== prev.hasMessage ||
    nextMessageId !== prev.messageId ||
    nextClientId !== prev.clientMessageId;

  if (!progressed) {
    return {
      state,
      applied: false,
      replayed: true,
      legacy: false,
      ignored: false,
      frontier: view.acceptanceFrontier,
      snapshotGeneration: view.snapshotGeneration,
      clearEtag: false,
      requestRefresh: view.acknowledgedFrontier < view.acceptanceFrontier,
      ...(view.activeAttempt.steer.persistedThrough === undefined
        ? {}
        : {persistedThrough: view.activeAttempt.steer.persistedThrough}),
      closed: view.activeAttempt.steer.closed,
    };
  }

  const nextFrontier = view.acceptanceFrontier + 1;
  const nextGeneration = view.snapshotGeneration + 1;
  const nextView: ViewSnapshotState = {
    ...view,
    acceptanceFrontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    activeAttempt: {
      ...view.activeAttempt,
      input: {
        accepted: true,
        ...(nextHasMessage === undefined ? {} : {hasMessage: nextHasMessage}),
        ...(nextMessageId === undefined ? {} : {messageId: nextMessageId}),
        ...(nextClientId === undefined ? {} : {clientMessageId: nextClientId}),
      },
    },
  };
  return {
    state: updateView(state, nextView),
    applied: true,
    replayed: false,
    legacy: false,
    ignored: false,
    frontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    clearEtag: true,
    requestRefresh: true,
    ...(view.activeAttempt.steer.persistedThrough === undefined
      ? {}
      : {persistedThrough: view.activeAttempt.steer.persistedThrough}),
    closed: view.activeAttempt.steer.closed,
  };
}

/**
 * Records an owned `steer` SSE notification. Legacy `steer` events lacking exact
 * correlation/watermark fields request a coalesced refresh without inventing progress.
 */
export function noteSteerEvent(
  state: TranscriptSnapshotState,
  viewKey: string,
  attemptId: number,
  event: RunSteerEvent,
): MarkerProgressResult {
  const turnId = nonemptyString(event.turn_id);
  const view = state.views[viewKey];
  if (!matchesOwnedAttempt(view, attemptId, turnId)) {
    return ignoredMarkerResult(state, view);
  }
  const prevSteer = view.activeAttempt.steer;
  const incomingPersistedThrough = parseNonnegativeSafeInteger(event.persisted_through);
  const incomingMarker = sanitizeSteerMarker({
    ...(typeof event.has_message === 'boolean' ? {has_message: event.has_message} : {}),
    ...(nonemptyString(event.message_id) === undefined
      ? {}
      : {message_id: event.message_id}),
    ...(isValidClientMessageId(event.client_message_id)
      ? {client_message_id: event.client_message_id}
      : {}),
    ...(parseSteerSequence(event.sequence) === undefined
      ? {}
      : {sequence: event.sequence}),
  });

  if (incomingPersistedThrough === undefined && incomingMarker === undefined) {
    // Legacy server steer notification: request refresh only without fabricating frontier progress.
    return {
      state,
      applied: false,
      replayed: false,
      legacy: true,
      ignored: false,
      frontier: view.acceptanceFrontier,
      snapshotGeneration: view.snapshotGeneration,
      clearEtag: false,
      requestRefresh: true,
      ...(prevSteer.persistedThrough === undefined
        ? {}
        : {persistedThrough: prevSteer.persistedThrough}),
      closed: prevSteer.closed,
    };
  }

  const nextPersistedThrough =
    incomingPersistedThrough === undefined
      ? prevSteer.persistedThrough
      : prevSteer.persistedThrough === undefined
        ? incomingPersistedThrough
        : Math.max(prevSteer.persistedThrough, incomingPersistedThrough);
  const watermarkAdvanced = nextPersistedThrough !== prevSteer.persistedThrough;

  const mergedMarker = mergeSteerMarker(
    prevSteer.lastSteer,
    prevSteer.highestSteerSequence,
    incomingMarker,
  );

  if (!watermarkAdvanced && !mergedMarker.changed) {
    return {
      state,
      applied: false,
      replayed: true,
      legacy: false,
      ignored: false,
      frontier: view.acceptanceFrontier,
      snapshotGeneration: view.snapshotGeneration,
      clearEtag: false,
      requestRefresh: view.acknowledgedFrontier < view.acceptanceFrontier,
      ...(prevSteer.persistedThrough === undefined
        ? {}
        : {persistedThrough: prevSteer.persistedThrough}),
      closed: prevSteer.closed,
    };
  }

  const nextFrontier = view.acceptanceFrontier + 1;
  const nextGeneration = view.snapshotGeneration + 1;
  const nextView: ViewSnapshotState = {
    ...view,
    acceptanceFrontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    activeAttempt: {
      ...view.activeAttempt,
      steer: {
        closed: prevSteer.closed,
        ...(nextPersistedThrough === undefined
          ? {}
          : {persistedThrough: nextPersistedThrough}),
        ...(mergedMarker.highestSeq === undefined
          ? {}
          : {highestSteerSequence: mergedMarker.highestSeq}),
        ...(mergedMarker.next === undefined ? {} : {lastSteer: mergedMarker.next}),
      },
    },
  };
  return {
    state: updateView(state, nextView),
    applied: true,
    replayed: false,
    legacy: false,
    ignored: false,
    frontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    clearEtag: true,
    requestRefresh: true,
    ...(nextPersistedThrough === undefined ? {} : {persistedThrough: nextPersistedThrough}),
    closed: prevSteer.closed,
  };
}

/**
 * Records an owned `steer_state` replay/watermark notification. Watermarks and
 * `closed` state are strictly monotonic and never regress on replayed/older frames.
 */
export function noteSteerStateEvent(
  state: TranscriptSnapshotState,
  viewKey: string,
  attemptId: number,
  event: RunSteerStateEvent,
): MarkerProgressResult {
  const turnId = nonemptyString(event.turn_id);
  const view = state.views[viewKey];
  if (!matchesOwnedAttempt(view, attemptId, turnId)) {
    return ignoredMarkerResult(state, view);
  }
  const prevSteer = view.activeAttempt.steer;
  const incomingPersistedThrough = parseNonnegativeSafeInteger(event.persisted_through);
  const incomingClosed = event.closed === true;
  const incomingMarker = sanitizeSteerMarker(event.last);

  const nextPersistedThrough =
    incomingPersistedThrough === undefined
      ? prevSteer.persistedThrough
      : prevSteer.persistedThrough === undefined
        ? incomingPersistedThrough
        : Math.max(prevSteer.persistedThrough, incomingPersistedThrough);
  const nextClosed = prevSteer.closed || incomingClosed;

  const watermarkAdvanced = nextPersistedThrough !== prevSteer.persistedThrough;
  const closedAdvanced = nextClosed !== prevSteer.closed;
  const mergedMarker = mergeSteerMarker(
    prevSteer.lastSteer,
    prevSteer.highestSteerSequence,
    incomingMarker,
  );

  if (!watermarkAdvanced && !closedAdvanced && !mergedMarker.changed) {
    return {
      state,
      applied: false,
      replayed: true,
      legacy: false,
      ignored: false,
      frontier: view.acceptanceFrontier,
      snapshotGeneration: view.snapshotGeneration,
      clearEtag: false,
      requestRefresh: view.acknowledgedFrontier < view.acceptanceFrontier,
      ...(prevSteer.persistedThrough === undefined
        ? {}
        : {persistedThrough: prevSteer.persistedThrough}),
      closed: prevSteer.closed,
    };
  }

  const nextFrontier = view.acceptanceFrontier + 1;
  const nextGeneration = view.snapshotGeneration + 1;
  const nextView: ViewSnapshotState = {
    ...view,
    acceptanceFrontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    activeAttempt: {
      ...view.activeAttempt,
      steer: {
        closed: nextClosed,
        ...(nextPersistedThrough === undefined
          ? {}
          : {persistedThrough: nextPersistedThrough}),
        ...(mergedMarker.highestSeq === undefined
          ? {}
          : {highestSteerSequence: mergedMarker.highestSeq}),
        ...(mergedMarker.next === undefined ? {} : {lastSteer: mergedMarker.next}),
      },
    },
  };
  return {
    state: updateView(state, nextView),
    applied: true,
    replayed: false,
    legacy: false,
    ignored: false,
    frontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    clearEtag: true,
    requestRefresh: true,
    ...(nextPersistedThrough === undefined ? {} : {persistedThrough: nextPersistedThrough}),
    closed: nextClosed,
  };
}

/**
 * Establishes an explicit terminal barrier for the matching owned run attempt.
 * Only a fresh full snapshot started AFTER this barrier can satisfy it; whether
 * canonical handoff is eligible to retire live content remains distinct from
 * failure/uncommitted partial retention.
 */
export function noteRunTerminal(
  state: TranscriptSnapshotState,
  viewKey: string,
  attemptId: number,
  options: {
    readonly turnId?: string;
    readonly outcome: RunTerminalOutcome;
    readonly retainPartialContent?: boolean;
    /** Actual server-end evidence accompanies this terminal; never inferred from `outcome`. */
    readonly serverEnded?: boolean;
  },
): TerminalBarrierResult {
  const view = state.views[viewKey];
  const turnId = nonemptyString(options.turnId);
  if (view === undefined || view.activeAttempt === undefined) {
    return {
      state,
      applied: false,
      ignored: true,
      frontier: view?.acceptanceFrontier ?? 0,
      snapshotGeneration: view?.snapshotGeneration ?? 0,
      clearEtag: false,
      requestRefresh: false,
      retainLivePartial: false,
    };
  }
  if (view.activeAttempt.attemptId !== attemptId) {
    return {
      state,
      applied: false,
      ignored: true,
      frontier: view.acceptanceFrontier,
      snapshotGeneration: view.snapshotGeneration,
      clearEtag: false,
      requestRefresh: false,
      retainLivePartial: view.lastTerminal?.retainPartialContent ?? false,
    };
  }
  if (
    turnId !== undefined &&
    view.activeAttempt.turnId !== undefined &&
    view.activeAttempt.turnId !== turnId
  ) {
    return {
      state,
      applied: false,
      ignored: true,
      frontier: view.acceptanceFrontier,
      snapshotGeneration: view.snapshotGeneration,
      clearEtag: false,
      requestRefresh: false,
      retainLivePartial: view.lastTerminal?.retainPartialContent ?? false,
    };
  }

  const retainPartialContent = defaultRetainPartial(
    options.outcome,
    options.retainPartialContent,
  );
  const existingTerminal = view.lastTerminal;
  if (
    existingTerminal !== undefined &&
    existingTerminal.attemptId === attemptId &&
    existingTerminal.outcome === options.outcome &&
    existingTerminal.retainPartialContent === retainPartialContent &&
    (options.serverEnded !== true || existingTerminal.serverEndFrontier !== undefined)
  ) {
    return {
      state,
      applied: false,
      ignored: false,
      frontier: view.acceptanceFrontier,
      snapshotGeneration: view.snapshotGeneration,
      clearEtag: false,
      requestRefresh: !existingTerminal.acknowledged,
      retainLivePartial: existingTerminal.retainPartialContent,
    };
  }

  const nextFrontier = view.acceptanceFrontier + 1;
  const nextGeneration = view.snapshotGeneration + 1;
  const resolvedTurnId = view.activeAttempt.turnId ?? turnId;
  const nextView: ViewSnapshotState = {
    ...view,
    acceptanceFrontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    lastTerminal: {
      attemptId,
      ...(resolvedTurnId === undefined ? {} : {turnId: resolvedTurnId}),
      outcome: options.outcome,
      retainPartialContent,
      terminalFrontier: nextFrontier,
      acknowledged: false,
      ...(options.serverEnded === true ? {serverEndFrontier: nextFrontier} : {}),
    },
  };
  return {
    state: updateView(state, nextView),
    applied: true,
    ignored: false,
    frontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    clearEtag: true,
    requestRefresh: true,
    retainLivePartial: retainPartialContent,
  };
}

/**
 * Upgrades the recorded terminal of the still-active `attemptId` with actual server-end evidence that arrived
 * after (or separately from) its local outcome. The outcome and partial-retention semantics are kept; the
 * first confirmation advances the frontier/generation so only a snapshot begun afterwards satisfies the
 * server-end barrier. A repeated confirmation, a wrong turn, an attempt without a terminal or a replaced
 * attempt changes nothing.
 */
export function confirmRunServerEnd(
  state: TranscriptSnapshotState,
  viewKey: string,
  attemptId: number | undefined,
  options: {readonly turnId?: string} = {},
): TerminalBarrierResult {
  const view = state.views[viewKey];
  const terminal = view?.lastTerminal;
  const turnId = nonemptyString(options.turnId);
  const owned =
    view !== undefined &&
    terminal !== undefined &&
    attemptId !== undefined &&
    view.activeAttempt?.attemptId === attemptId &&
    terminal.attemptId === attemptId &&
    (turnId === undefined || terminal.turnId === turnId);
  if (!owned || terminal.serverEndFrontier !== undefined) {
    return {
      state,
      applied: false,
      // A repeat for the owned attempt is valid but idempotent; anything else is not this run's evidence.
      ignored: !owned,
      frontier: view?.acceptanceFrontier ?? 0,
      snapshotGeneration: view?.snapshotGeneration ?? 0,
      clearEtag: false,
      requestRefresh: false,
      retainLivePartial: terminal?.retainPartialContent ?? false,
    };
  }
  const nextFrontier = view.acceptanceFrontier + 1;
  const nextGeneration = view.snapshotGeneration + 1;
  return {
    state: updateView(state, {
      ...view,
      acceptanceFrontier: nextFrontier,
      snapshotGeneration: nextGeneration,
      lastTerminal: {...terminal, serverEndFrontier: nextFrontier, acknowledged: false},
    }),
    applied: true,
    ignored: false,
    frontier: nextFrontier,
    snapshotGeneration: nextGeneration,
    clearEtag: true,
    requestRefresh: true,
    retainLivePartial: terminal.retainPartialContent,
  };
}

/**
 * Captures a causal snapshot request ticket synchronously before awaiting `fetchSession`
 * and `ensureHistory`. Must be checked via `isSnapshotTicketCurrent` / `applySnapshotSuccess`.
 */
export function beginSnapshotRequest(
  state: TranscriptSnapshotState,
  viewKey: string,
): {state: TranscriptSnapshotState; ticket: SnapshotRequestTicket} {
  const ensured = ensureView(state, viewKey);
  const requestOrdinal = ensured.state.nextRequestOrdinal;
  const view = ensured.view;
  const nextView: ViewSnapshotState = {
    ...view,
    latestRequestOrdinal: requestOrdinal,
  };
  const nextState: TranscriptSnapshotState = {
    ...ensured.state,
    nextRequestOrdinal: requestOrdinal + 1,
    views: {...ensured.state.views, [viewKey]: nextView},
  };
  const ticket: SnapshotRequestTicket = {
    viewKey,
    incarnation: view.incarnation,
    requestOrdinal,
    snapshotGeneration: view.snapshotGeneration,
    capturedFrontier: view.acceptanceFrontier,
    ...(view.activeAttempt === undefined ? {} : {attemptId: view.activeAttempt.attemptId}),
    ...(view.activeAttempt?.turnId === undefined
      ? {}
      : {turnId: view.activeAttempt.turnId}),
    ...(view.lastTerminal === undefined
      ? {}
      : {terminalBarrierFrontier: view.lastTerminal.terminalFrontier}),
  };
  return {state: nextState, ticket};
}

/**
 * Pure read-only check determining whether a ticket captured before awaits is still
 * current and eligible to apply its snapshot/ETag/acknowledgments.
 */
export function isSnapshotTicketCurrent(
  state: TranscriptSnapshotState,
  ticket: SnapshotRequestTicket,
): SnapshotTicketCheck {
  const view = state.views[ticket.viewKey];
  if (view === undefined) {
    return {current: false, reason: 'disposed'};
  }
  if (view.incarnation !== ticket.incarnation) {
    return {current: false, reason: 'incarnation_mismatch'};
  }
  if (view.snapshotGeneration !== ticket.snapshotGeneration) {
    return {current: false, reason: 'generation_stale'};
  }
  if (ticket.requestOrdinal !== view.latestRequestOrdinal) {
    return {current: false, reason: 'superseded_by_newer_request'};
  }
  return {current: true};
}

/**
 * Applies a successful 200 OK full snapshot (after fetch and history awaits).
 * Acknowledges ONLY the frontier captured when `ticket` started, never evidence
 * received after request start, and evaluates terminal handoff eligibility.
 */
export function applySnapshotSuccess(
  state: TranscriptSnapshotState,
  ticket: SnapshotRequestTicket,
): SnapshotApplyResult {
  const check = isSnapshotTicketCurrent(state, ticket);
  const view = state.views[ticket.viewKey];
  if (!check.current || view === undefined) {
    return {
      state,
      applied: false,
      ...(check.reason === undefined ? {} : {reason: check.reason}),
      allowApply: false,
      allowRememberEtag: false,
      allowHydrate: false,
      acknowledgedFrontier: view?.acknowledgedFrontier ?? 0,
      satisfiesTerminalBarrier: false,
      satisfiesServerEndBarrier: false,
      canonicalHandoffEligible: false,
      retainLivePartial: view?.lastTerminal?.retainPartialContent ?? false,
    };
  }

  const nextAcknowledgedFrontier = Math.max(
    view.acknowledgedFrontier,
    ticket.capturedFrontier,
  );

  const terminal = view.lastTerminal;
  const satisfiesTerminalBarrier =
    terminal !== undefined &&
    ticket.attemptId === terminal.attemptId &&
    ticket.terminalBarrierFrontier !== undefined &&
    ticket.capturedFrontier >= terminal.terminalFrontier;
  const satisfiesServerEndBarrier =
    satisfiesTerminalBarrier &&
    terminal.serverEndFrontier !== undefined &&
    ticket.capturedFrontier >= terminal.serverEndFrontier;

  const nextTerminal =
    satisfiesTerminalBarrier && !terminal.acknowledged
      ? {...terminal, acknowledged: true}
      : terminal;

  const retainLivePartial = nextTerminal?.retainPartialContent ?? false;
  const canonicalHandoffEligible = satisfiesTerminalBarrier && !retainLivePartial;

  const nextView: ViewSnapshotState = {
    ...view,
    acknowledgedFrontier: nextAcknowledgedFrontier,
    lastAppliedRequestOrdinal: ticket.requestOrdinal,
    ...(nextTerminal === undefined ? {} : {lastTerminal: nextTerminal}),
  };

  return {
    state: updateView(state, nextView),
    applied: true,
    allowApply: true,
    allowRememberEtag: true,
    allowHydrate: true,
    acknowledgedFrontier: nextAcknowledgedFrontier,
    satisfiesTerminalBarrier,
    satisfiesServerEndBarrier,
    canonicalHandoffEligible,
    retainLivePartial,
  };
}

/**
 * Records a non-200 snapshot result (`304 Not Modified`, error, or abort).
 * Never manufactures frontier acknowledgment, hydration, or terminal handoff.
 */
export function completeSnapshotNonSuccess(
  state: TranscriptSnapshotState,
  ticket: SnapshotRequestTicket,
  _outcome: 'not_modified' | 'error' | 'aborted',
): SnapshotNonSuccessResult {
  const check = isSnapshotTicketCurrent(state, ticket);
  return {
    state,
    recorded: check.current,
    allowApply: false,
    allowRememberEtag: false,
    allowHydrate: false,
    satisfiesTerminalBarrier: false,
    satisfiesServerEndBarrier: false,
    canonicalHandoffEligible: false,
  };
}

/**
 * Whether `viewKey` has an unacknowledged accepted-input, attach, or terminal
 * frontier requiring an unconditional fresh fetch (caller must clear ETag).
 */
export function needsUnconditionalSnapshot(
  state: TranscriptSnapshotState,
  viewKey: string,
): boolean {
  const view = state.views[viewKey];
  if (view === undefined) {
    return false;
  }
  return view.acknowledgedFrontier < view.acceptanceFrontier;
}
