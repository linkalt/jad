/**
 * @file transcript-lifecycle.ts
 * @input Per-view run lifecycle events, snapshot ETags, retention checks, and async snapshot/history loaders
 * @output Single-owner TranscriptLifecycle coordinator, executeTranscriptSnapshot orchestration, and the
 *   destructive-operation, run-cleanup, detach, quiet-stream and transcript-drain seams consumed by App
 * @position Step 15 lifecycle/ticket/ETag/refresh integration seam; since Step 16 also the sole owner of
 *   pending initiating/steering input bookkeeping (same attempts, frontiers and incarnations), publishing
 *   presentation ops through `onPendingInputs`; its attempt/clear ops also own App's assistant presentation
 *   (`assistant-presentation.ts`) and its terminal op fences that presentation's clean-terminal handoff to the
 *   witnessed revision; the handoff consumes this lifecycle's terminals and server-end barriers.
 */

import type {ConditionalResult, SessionRunState} from './api.ts';
import type {MessageRecord} from './app-types.ts';
import type {
  RunInputAcceptedEvent,
  RunSteerDroppedEvent,
  RunSteerEvent,
  RunSteerStateEvent,
} from './message-annotations.ts';
import type {PendingOverlayAnchor, PendingPresentationOp} from './pending-input-integration.ts';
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
  type MarkerApplyResult,
  type PendingInputDisposition,
  type PendingInputOrigin,
  type PendingRunInputsState,
  type ViewPendingInputsState,
} from './pending-run-inputs.ts';
import {snapshotEndsLocalRun} from './session-run-status.ts';
import {forgetSnapshotEtags, rememberSnapshotEtag} from './snapshot-etags.ts';
import {
  EMPTY_TRANSCRIPT_SNAPSHOT_STATE,
  applySnapshotSuccess,
  beginRunAttempt,
  beginSnapshotRequest,
  bindRunTurnId,
  completeSnapshotNonSuccess,
  confirmRunServerEnd,
  disposeView,
  isSnapshotTicketCurrent,
  needsUnconditionalSnapshot,
  noteAcceptedInput,
  noteRunTerminal,
  noteSteerEvent,
  noteSteerStateEvent,
  resetView,
  type BeginRunAttemptResult,
  type BindRunTurnIdResult,
  type MarkerProgressResult,
  type RunAttemptKind,
  type RunTerminalOutcome,
  type SnapshotApplyResult,
  type SnapshotNonSuccessResult,
  type SnapshotRequestTicket,
  type SnapshotTicketCheck,
  type TerminalBarrierResult,
  type TranscriptSnapshotState,
  type ViewSnapshotState,
} from './transcript-snapshot-state.ts';

export interface TranscriptLifecycleOptions {
  readonly etags?: Map<string, string>;
  readonly isViewRetained: (viewKey: string) => boolean;
  readonly onRequestRefresh?: (viewKey: string) => void;
  /**
   * Receives every pending-input presentation change in lifecycle order (attempt on a new attempt; clear on
   * reset or disposal; add on action creation; remove on a failure/drop disposition; canonical on snapshot
   * commit; terminal when an attempt's terminal is first recorded). The attempt and clear ops also own the
   * view's assistant presentation, and terminal fences its clean-terminal handoff to the witnessed revision.
   */
  readonly onPendingInputs?: (op: PendingPresentationOp) => void;
}

/** One real local user action, registered once at its creation boundary. */
export interface PendingInputCreation {
  readonly origin: PendingInputOrigin;
  readonly localId: string;
  readonly message: MessageRecord;
  readonly clientMessageId?: string;
  readonly anchor: PendingOverlayAnchor;
}

export interface ListWriteGuard {
  readonly incarnation: number | undefined;
  readonly lastAppliedRequestOrdinal: number;
}

/**
 * Ownership of one destructive per-view operation (reset, front compaction,
 * ordinary compaction). It is the view's incarnation captured after any entry
 * invalidation; every run attempt, reset, disposal and reopen allocates a new
 * incarnation, so a captured owner is current only while nothing has replaced it.
 */
export interface ViewOperationOwner {
  readonly viewKey: string;
  readonly incarnation: number;
}

export interface PreparedHistoryUpdate {
  readonly ok: boolean;
  readonly commitHistory?: () => void;
}

export interface TranscriptSnapshotExecutionParams<TSnapshot> {
  readonly lifecycle: TranscriptLifecycle;
  readonly viewKey: string;
  readonly isCancelled: () => boolean;
  readonly fetchSnapshot: (etag: string | undefined) => Promise<ConditionalResult<TSnapshot>>;
  readonly prepareHistory: (
    snapshot: TSnapshot,
    isStillCurrent: () => boolean,
  ) => Promise<PreparedHistoryUpdate>;
  readonly commitSnapshot: (
    snapshot: TSnapshot,
    applyResult: SnapshotApplyResult,
    ticket: SnapshotRequestTicket,
    commitHistory: (() => void) | undefined,
  ) => void;
}

export type TranscriptSnapshotExecutionOutcome =
  | {readonly applied: false}
  | {
      readonly applied: true;
      readonly applyResult: SnapshotApplyResult;
      readonly ticket: SnapshotRequestTicket;
    };

export interface TranscriptLifecycle {
  getState(): TranscriptSnapshotState;
  getViewState(viewKey: string): ViewSnapshotState | undefined;
  getLastAppliedResult(viewKey: string): SnapshotApplyResult | undefined;
  getEtag(viewKey: string): string | undefined;
  isViewRetained(viewKey: string): boolean;
  needsUnconditional(viewKey: string): boolean;
  viewsNeedingUnconditionalSnapshot(): string[];
  ensureIncarnation(viewKey: string): number;
  isIncarnationCurrent(viewKey: string, incarnation: number): boolean;
  beginViewOperation(
    viewKey: string,
    options: {readonly invalidate: boolean},
  ): ViewOperationOwner;
  isViewOperationCurrent(owner: ViewOperationOwner): boolean;
  completeViewOperation(owner: ViewOperationOwner): ViewOperationOwner | undefined;
  captureListGuard(viewKey: string): ListWriteGuard;
  canApplyListMessages(viewKey: string, guard: ListWriteGuard): boolean;
  beginRunAttempt(
    viewKey: string,
    options: {readonly kind: RunAttemptKind; readonly turnId?: string},
  ): BeginRunAttemptResult;
  isAttemptCurrent(viewKey: string, attemptId: number): boolean;
  bindRunTurnId(viewKey: string, attemptId: number, turnId: string): BindRunTurnIdResult;
  hasTerminalForAttempt(viewKey: string, attemptId: number): boolean;
  noteRunTerminal(
    viewKey: string,
    attemptId: number | undefined,
    options: {
      readonly turnId?: string;
      readonly outcome: RunTerminalOutcome;
      readonly retainPartialContent?: boolean;
      /**
       * Actual server-end evidence (terminal SSE success/error, idle/no-active-run only about a run established
       * before that observation, recognized terminal run status). A local outcome alone never sets it. On an
       * attempt whose terminal is already recorded it upgrades that terminal's evidence without replacing its
       * outcome.
       */
      readonly serverEnded?: boolean;
    },
  ): TerminalBarrierResult;
  /**
   * Later server-end evidence for the view's current, already terminal attempt bound to `turnId` (a fresh
   * poll reporting that turn terminal). Idempotent; ignored for another turn or a replaced/disposed view.
   */
  confirmRunServerEnd(viewKey: string, turnId: string): TerminalBarrierResult;
  /** Retained views whose current attempt ended locally on a known turn without server-end evidence yet. */
  unconfirmedServerEndTurns(): Array<readonly [string, string]>;
  resetView(viewKey: string): void;
  disposeViews(viewKeys: Iterable<string>): void;
  beginSnapshotRequest(viewKey: string): {
    readonly ticket: SnapshotRequestTicket;
    readonly etag: string | undefined;
  };
  isSnapshotTicketCurrent(ticket: SnapshotRequestTicket): SnapshotTicketCheck;
  isAppliedSnapshotCurrent(ticket: SnapshotRequestTicket): boolean;
  applySnapshotSuccess(
    ticket: SnapshotRequestTicket,
    responseEtag: string | undefined,
  ): SnapshotApplyResult;
  completeSnapshotNonSuccess(
    ticket: SnapshotRequestTicket,
    outcome: 'not_modified' | 'error' | 'aborted',
  ): SnapshotNonSuccessResult;
  /** The retained, current attempt a new steering action may join; none once the attempt is terminal. */
  steerableAttempt(viewKey: string): number | undefined;
  getPendingInputs(viewKey: string): ViewPendingInputsState | undefined;
  /** Creation-only: registers one local action of the current attempt; false when not owned or a duplicate. */
  enqueuePendingInput(viewKey: string, attemptId: number, input: PendingInputCreation): boolean;
  /** HTTP 202 for a steer: enqueue sequence only, never persistence. */
  recordSteerEnqueued(
    viewKey: string,
    attemptId: number,
    localId: string,
    sequence: number | undefined,
  ): readonly PendingInputDisposition[];
  /** A definitive HTTP rejection of the action's own request; proven-persisted actions are kept. */
  failPendingInputRequest(
    viewKey: string,
    attemptId: number,
    localId: string,
    reason?: string,
  ): PendingInputDisposition | undefined;
  noteInputAccepted(
    viewKey: string,
    attemptId: number,
    event: RunInputAcceptedEvent,
  ): readonly PendingInputDisposition[];
  noteSteer(viewKey: string, attemptId: number, event: RunSteerEvent): readonly PendingInputDisposition[];
  noteSteerState(
    viewKey: string,
    attemptId: number,
    event: RunSteerStateEvent,
  ): readonly PendingInputDisposition[];
  noteSteerDropped(
    viewKey: string,
    attemptId: number,
    event: RunSteerDroppedEvent,
  ): readonly PendingInputDisposition[];
  /**
   * Reconciles the view's pending actions with the canonical rows of the snapshot just applied under
   * `ticket` (its fixed captured frontier and attempt), hands an attempt's remaining actions to a snapshot
   * begun after its confirmed server end (never after a local outcome alone), and publishes the result with
   * `isPublished` (the commit's shared decision).
   */
  reconcilePendingSnapshot(
    ticket: SnapshotRequestTicket,
    applyResult: SnapshotApplyResult,
    canonicalMessages: readonly MessageRecord[],
    isPublished: () => boolean,
  ): readonly string[];
}

export function createTranscriptLifecycle(
  options: TranscriptLifecycleOptions,
): TranscriptLifecycle {
  let state: TranscriptSnapshotState = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;
  let pending: PendingRunInputsState = EMPTY_PENDING_RUN_INPUTS_STATE;
  const etags = options.etags ?? new Map<string, string>();
  const lastAppliedByView = new Map<string, SnapshotApplyResult>();

  const isRetained = (viewKey: string): boolean => options.isViewRetained(viewKey);
  const emit = (op: PendingPresentationOp): void => options.onPendingInputs?.(op);
  const clearPending = (viewKey: string): void => {
    pending = clearPendingInputsForView(pending, viewKey);
    emit({kind: 'clear', viewKey});
  };
  const emitRemovals = (
    viewKey: string,
    dispositions: readonly PendingInputDisposition[],
  ): void => {
    if (dispositions.length > 0) {
      emit({kind: 'remove', viewKey, localIds: dispositions.map(disposition => disposition.localId)});
    }
  };
  const confirmServerEnd = (
    viewKey: string,
    attemptId: number | undefined,
    turnId: string | undefined,
  ): TerminalBarrierResult => {
    const result = confirmRunServerEnd(state, viewKey, attemptId, turnId === undefined ? {} : {turnId});
    state = result.state;
    if (result.clearEtag) {
      etags.delete(viewKey);
    }
    if (result.requestRefresh && isRetained(viewKey)) {
      options.onRequestRefresh?.(viewKey);
    }
    return result;
  };
  const ownsAttempt = (viewKey: string, attemptId: number): boolean =>
    isRetained(viewKey) && state.views[viewKey]?.activeAttempt?.attemptId === attemptId;
  // One marker: its snapshot-state transition once, then the pending transition with the frontier that
  // transition returned (never a later one), then ETag/refresh per their results.
  const applyMarker = (
    viewKey: string,
    progress: MarkerProgressResult,
    applyPending: (frontier: number) => MarkerApplyResult,
  ): readonly PendingInputDisposition[] => {
    if (progress.ignored) {
      return [];
    }
    state = progress.state;
    if (progress.clearEtag) {
      etags.delete(viewKey);
    }
    const applied = applyPending(progress.frontier);
    pending = applied.state;
    emitRemovals(viewKey, applied.dispositions);
    if (applied.settingsPatch !== undefined) {
      emit({kind: 'settings', viewKey, ...applied.settingsPatch});
    }
    if (progress.requestRefresh || applied.legacyRefreshHint) {
      options.onRequestRefresh?.(viewKey);
    }
    return applied.dispositions;
  };

  const lifecycle: TranscriptLifecycle = {
    getState: () => state,
    getViewState: viewKey => state.views[viewKey],
    getLastAppliedResult: viewKey => lastAppliedByView.get(viewKey),
    getEtag: viewKey => etags.get(viewKey),
    isViewRetained: isRetained,
    needsUnconditional: viewKey => needsUnconditionalSnapshot(state, viewKey),

    viewsNeedingUnconditionalSnapshot(): string[] {
      const pending: string[] = [];
      for (const viewKey of Object.keys(state.views)) {
        if (isRetained(viewKey) && needsUnconditionalSnapshot(state, viewKey)) {
          pending.push(viewKey);
        }
      }
      return pending;
    },

    ensureIncarnation(viewKey: string): number {
      const existing = state.views[viewKey];
      if (existing !== undefined) {
        return existing.incarnation;
      }
      state = resetView(state, viewKey);
      return state.views[viewKey]!.incarnation;
    },

    isIncarnationCurrent(viewKey: string, incarnation: number): boolean {
      return isRetained(viewKey) && state.views[viewKey]?.incarnation === incarnation;
    },

    beginViewOperation(viewKey, operationOptions) {
      if (!isRetained(viewKey)) {
        // Incarnations start at 1, so this owner can never become current.
        return {viewKey, incarnation: 0};
      }
      if (operationOptions.invalidate) {
        lifecycle.resetView(viewKey);
      }
      return {viewKey, incarnation: lifecycle.ensureIncarnation(viewKey)};
    },

    isViewOperationCurrent(owner) {
      return lifecycle.isIncarnationCurrent(owner.viewKey, owner.incarnation);
    },

    completeViewOperation(owner) {
      // Only the operation that still owns the view may invalidate it again:
      // a disposed, reopened or newer-run incarnation is left untouched.
      if (!lifecycle.isViewOperationCurrent(owner)) {
        return undefined;
      }
      lifecycle.resetView(owner.viewKey);
      return {viewKey: owner.viewKey, incarnation: lifecycle.ensureIncarnation(owner.viewKey)};
    },

    captureListGuard(viewKey: string): ListWriteGuard {
      const view = state.views[viewKey];
      return {
        incarnation: view?.incarnation,
        lastAppliedRequestOrdinal: view?.lastAppliedRequestOrdinal ?? 0,
      };
    },

    canApplyListMessages(viewKey: string, guard: ListWriteGuard): boolean {
      if (!isRetained(viewKey)) {
        return false;
      }
      const view = state.views[viewKey];
      if (view?.incarnation !== guard.incarnation) {
        return false;
      }
      if ((view?.lastAppliedRequestOrdinal ?? 0) !== guard.lastAppliedRequestOrdinal) {
        return false;
      }
      if (
        view?.activeAttempt !== undefined &&
        view.lastTerminal?.attemptId !== view.activeAttempt.attemptId
      ) {
        return false;
      }
      return !needsUnconditionalSnapshot(state, viewKey);
    },

    beginRunAttempt(viewKey, attemptOptions) {
      const result = beginRunAttempt(state, viewKey, attemptOptions);
      state = result.state;
      lastAppliedByView.delete(viewKey);
      if (result.clearEtag || attemptOptions.kind === 'submit') {
        etags.delete(viewKey);
      }
      // The same attempt owns the view's pending actions; an earlier attempt's overlays are replaced.
      pending = beginPendingRunAttempt(pending, {
        viewKey,
        attemptId: result.attemptId,
        ...(attemptOptions.turnId === undefined ? {} : {turnId: attemptOptions.turnId}),
      });
      emit({
        kind: 'attempt',
        viewKey,
        attemptId: result.attemptId,
        ...(attemptOptions.turnId === undefined ? {} : {turnId: attemptOptions.turnId}),
      });
      return result;
    },

    isAttemptCurrent(viewKey, attemptId) {
      return isRetained(viewKey) && state.views[viewKey]?.activeAttempt?.attemptId === attemptId;
    },

    bindRunTurnId(viewKey, attemptId, turnId) {
      if (!isRetained(viewKey)) {
        return {state, bound: false, changed: false};
      }
      const result = bindRunTurnId(state, viewKey, attemptId, turnId);
      state = result.state;
      if (result.bound) {
        pending = bindPendingRunTurnId(pending, viewKey, attemptId, turnId);
      }
      return result;
    },

    hasTerminalForAttempt(viewKey, attemptId) {
      return state.views[viewKey]?.lastTerminal?.attemptId === attemptId;
    },

    noteRunTerminal(viewKey, attemptId, terminalOptions) {
      const view = state.views[viewKey];
      const targetAttemptId = attemptId ?? view?.activeAttempt?.attemptId;
      if (view === undefined || targetAttemptId === undefined) {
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

      const existingTerminal = view.lastTerminal;
      if (existingTerminal !== undefined && existingTerminal.attemptId === targetAttemptId) {
        // Never overwrite a previously recorded terminal outcome for the same attempt
        // with a generic finally/abort/unknown outcome, and avoid re-triggering
        // refresh when the barrier's initial refresh was already dispatched. Stronger
        // server-end evidence only upgrades the recorded terminal.
        if (terminalOptions.serverEnded === true && existingTerminal.serverEndFrontier === undefined) {
          return confirmServerEnd(viewKey, targetAttemptId, terminalOptions.turnId);
        }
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

      const result = noteRunTerminal(state, viewKey, targetAttemptId, terminalOptions);
      state = result.state;
      if (result.applied) {
        // Before any refresh it requests: the assistant presentation stamps the revision this terminal saw.
        emit({kind: 'terminal', viewKey, attemptId: targetAttemptId});
      }
      if (result.clearEtag) {
        etags.delete(viewKey);
      }
      if (result.requestRefresh && isRetained(viewKey)) {
        options.onRequestRefresh?.(viewKey);
      }
      return result;
    },

    confirmRunServerEnd(viewKey, turnId) {
      const attemptId = isRetained(viewKey) ? state.views[viewKey]?.activeAttempt?.attemptId : undefined;
      return confirmServerEnd(viewKey, attemptId, turnId);
    },

    unconfirmedServerEndTurns() {
      const turns: Array<readonly [string, string]> = [];
      for (const [viewKey, view] of Object.entries(state.views)) {
        const terminal = view.lastTerminal;
        if (
          terminal !== undefined &&
          terminal.serverEndFrontier === undefined &&
          terminal.turnId !== undefined &&
          terminal.attemptId === view.activeAttempt?.attemptId &&
          isRetained(viewKey)
        ) {
          turns.push([viewKey, terminal.turnId]);
        }
      }
      return turns;
    },

    resetView(viewKey) {
      state = resetView(state, viewKey);
      etags.delete(viewKey);
      lastAppliedByView.delete(viewKey);
      clearPending(viewKey);
    },

    disposeViews(viewKeys) {
      for (const key of viewKeys) {
        state = disposeView(state, key);
        lastAppliedByView.delete(key);
        clearPending(key);
      }
      forgetSnapshotEtags(etags, viewKeys);
    },

    beginSnapshotRequest(viewKey) {
      const started = beginSnapshotRequest(state, viewKey);
      state = started.state;
      const unconditional = needsUnconditionalSnapshot(state, viewKey);
      if (unconditional) {
        etags.delete(viewKey);
      }
      return {
        ticket: started.ticket,
        etag: unconditional ? undefined : etags.get(viewKey),
      };
    },

    isSnapshotTicketCurrent(ticket) {
      const check = isSnapshotTicketCurrent(state, ticket);
      if (!check.current) {
        return check;
      }
      if (!isRetained(ticket.viewKey)) {
        return {current: false, reason: 'disposed'};
      }
      return check;
    },

    isAppliedSnapshotCurrent(ticket) {
      if (!isRetained(ticket.viewKey)) {
        return false;
      }
      const view = state.views[ticket.viewKey];
      return (
        view !== undefined &&
        view.incarnation === ticket.incarnation &&
        view.snapshotGeneration === ticket.snapshotGeneration &&
        view.lastAppliedRequestOrdinal === ticket.requestOrdinal
      );
    },

    applySnapshotSuccess(ticket, responseEtag) {
      if (!isRetained(ticket.viewKey)) {
        const view = state.views[ticket.viewKey];
        return {
          state,
          applied: false,
          reason: 'disposed',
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
      const result = applySnapshotSuccess(state, ticket);
      state = result.state;
      if (result.allowRememberEtag) {
        rememberSnapshotEtag(etags, ticket.viewKey, responseEtag);
      }
      if (result.allowApply) {
        lastAppliedByView.set(ticket.viewKey, result);
      }
      return result;
    },

    completeSnapshotNonSuccess(ticket, outcome) {
      const result = completeSnapshotNonSuccess(state, ticket, outcome);
      state = result.state;
      return result;
    },

    steerableAttempt(viewKey) {
      const attempt = state.views[viewKey]?.activeAttempt;
      if (
        attempt === undefined ||
        !isRetained(viewKey) ||
        lifecycle.hasTerminalForAttempt(viewKey, attempt.attemptId) ||
        pending.views[viewKey]?.attemptId !== attempt.attemptId
      ) {
        return undefined;
      }
      return attempt.attemptId;
    },

    getPendingInputs: viewKey => pending.views[viewKey],

    enqueuePendingInput(viewKey, attemptId, input) {
      if (!ownsAttempt(viewKey, attemptId)) {
        return false;
      }
      const enqueueOptions = {
        viewKey,
        attemptId,
        localId: input.localId,
        message: input.message,
        ...(input.clientMessageId === undefined ? {} : {clientMessageId: input.clientMessageId}),
      };
      const next =
        input.origin === 'initiating'
          ? enqueuePendingInitiatingInput(pending, enqueueOptions)
          : enqueuePendingSteerInput(pending, enqueueOptions);
      if (next === pending) {
        return false;
      }
      pending = next;
      // An acceptance that arrived first already put its settings on the pending entry's message.
      const accepted = next.views[viewKey]?.entries.find(entry => entry.localId === input.localId);
      const acceptedSettings =
        input.origin === 'initiating' ? accepted?.message.settings : undefined;
      emit({
        kind: 'add',
        viewKey,
        localId: input.localId,
        message:
          acceptedSettings === undefined
            ? input.message
            : {...input.message, settings: {...acceptedSettings}},
        anchor: input.anchor,
      });
      return true;
    },

    recordSteerEnqueued(viewKey, attemptId, localId, sequence) {
      if (!ownsAttempt(viewKey, attemptId)) {
        return [];
      }
      const result = recordSteerEnqueued(pending, {
        viewKey,
        attemptId,
        localId,
        ...(sequence === undefined ? {} : {sequence}),
      });
      pending = result.state;
      const dispositions = result.disposition === undefined ? [] : [result.disposition];
      emitRemovals(viewKey, dispositions);
      return dispositions;
    },

    failPendingInputRequest(viewKey, attemptId, localId, reason) {
      if (!ownsAttempt(viewKey, attemptId)) {
        return undefined;
      }
      const result = failPendingInputRequest(pending, {
        viewKey,
        attemptId,
        localId,
        ...(reason === undefined ? {} : {reason}),
      });
      pending = result.state;
      if (result.disposition !== undefined) {
        emitRemovals(viewKey, [result.disposition]);
      }
      return result.disposition;
    },

    noteInputAccepted(viewKey, attemptId, event) {
      if (!isRetained(viewKey)) {
        return [];
      }
      return applyMarker(viewKey, noteAcceptedInput(state, viewKey, attemptId, event), frontier =>
        applyInputAcceptedMarker(pending, {viewKey, attemptId, event, frontier}),
      );
    },

    noteSteer(viewKey, attemptId, event) {
      if (!isRetained(viewKey)) {
        return [];
      }
      return applyMarker(viewKey, noteSteerEvent(state, viewKey, attemptId, event), frontier =>
        applySteerMarker(pending, {viewKey, attemptId, event, frontier}),
      );
    },

    noteSteerState(viewKey, attemptId, event) {
      if (!isRetained(viewKey)) {
        return [];
      }
      return applyMarker(viewKey, noteSteerStateEvent(state, viewKey, attemptId, event), frontier =>
        applySteerStateMarker(pending, {viewKey, attemptId, event, frontier}),
      );
    },

    noteSteerDropped(viewKey, attemptId, event) {
      // Negative evidence only: no frontier, generation or ETag change.
      if (!ownsAttempt(viewKey, attemptId)) {
        return [];
      }
      const applied = applySteerDroppedMarker(pending, {viewKey, attemptId, event});
      pending = applied.state;
      emitRemovals(viewKey, applied.dispositions);
      if (applied.legacyRefreshHint) {
        options.onRequestRefresh?.(viewKey);
      }
      return applied.dispositions;
    },

    reconcilePendingSnapshot(ticket, applyResult, canonicalMessages, isPublished) {
      const viewKey = ticket.viewKey;
      if (!applyResult.allowApply || !lifecycle.isAppliedSnapshotCurrent(ticket)) {
        return [];
      }
      const retired: string[] = [];
      if (pending.views[viewKey] !== undefined) {
        const result = reconcilePendingInputs(pending, {
          viewKey,
          canonicalMessages,
          isApplicableFullSnapshot: true,
          snapshotCapturedFrontier: ticket.capturedFrontier,
          ...(ticket.attemptId === undefined ? {} : {attemptId: ticket.attemptId}),
        });
        pending = result.state;
        retired.push(...result.retiredLocalIds);
        // A snapshot begun after confirmed server end of the attempt is authoritative for everything that
        // attempt could still append; its remaining actions hand off to it (old servers send no markers).
        // A local outcome (detach, cleanup, accepted stop, request failure, disconnect) whatever its label
        // does not prove the server stopped writing, so without that evidence those actions stay pending.
        const view = pending.views[viewKey];
        const terminal = state.views[viewKey]?.lastTerminal;
        if (
          view !== undefined &&
          view.entries.length > 0 &&
          applyResult.satisfiesServerEndBarrier &&
          terminal?.attemptId === view.attemptId
        ) {
          retired.push(...view.entries.map(entry => entry.localId));
          pending = clearPendingInputsForView(pending, viewKey);
        }
      }
      emit({
        kind: 'canonical',
        viewKey,
        ordinal: ticket.requestOrdinal,
        retiredLocalIds: retired,
        isPublished,
      });
      return retired;
    },
  };
  return lifecycle;
}

/**
 * Executes one snapshot load under a causal ticket captured before awaits.
 * Enforces ticket + cancellation + retention checks across `fetchSnapshot` and
 * `prepareHistory`, preventing stale history writes, ETag updates, hydration,
 * or terminal barrier acknowledgment.
 */
export async function executeTranscriptSnapshot<TSnapshot>(
  params: TranscriptSnapshotExecutionParams<TSnapshot>,
): Promise<TranscriptSnapshotExecutionOutcome> {
  const {
    lifecycle,
    viewKey,
    isCancelled,
    fetchSnapshot,
    prepareHistory,
    commitSnapshot,
  } = params;

  if (isCancelled() || !lifecycle.isViewRetained(viewKey)) {
    return {applied: false};
  }

  const {ticket, etag} = lifecycle.beginSnapshotRequest(viewKey);
  let result: ConditionalResult<TSnapshot>;
  try {
    result = await fetchSnapshot(etag);
  } catch (error) {
    lifecycle.completeSnapshotNonSuccess(ticket, isCancelled() ? 'aborted' : 'error');
    throw error;
  }

  if (isCancelled() || !lifecycle.isSnapshotTicketCurrent(ticket).current) {
    lifecycle.completeSnapshotNonSuccess(ticket, isCancelled() ? 'aborted' : 'error');
    return {applied: false};
  }
  if (result.kind !== 'ok') {
    lifecycle.completeSnapshotNonSuccess(ticket, 'not_modified');
    return {applied: false};
  }

  const snapshot = result.value;
  let historyPrep: PreparedHistoryUpdate;
  try {
    historyPrep = await prepareHistory(snapshot, () =>
      !isCancelled() && lifecycle.isSnapshotTicketCurrent(ticket).current,
    );
  } catch (error) {
    lifecycle.completeSnapshotNonSuccess(ticket, isCancelled() ? 'aborted' : 'error');
    throw error;
  }

  if (!historyPrep.ok || isCancelled() || !lifecycle.isSnapshotTicketCurrent(ticket).current) {
    lifecycle.completeSnapshotNonSuccess(ticket, isCancelled() ? 'aborted' : 'error');
    return {applied: false};
  }

  const applyResult = lifecycle.applySnapshotSuccess(ticket, result.etag);
  if (!applyResult.allowApply) {
    return {applied: false};
  }

  commitSnapshot(snapshot, applyResult, ticket, historyPrep.commitHistory);
  return {applied: true, applyResult, ticket};
}

export type OwnedViewOperationResult<T> =
  | {readonly owned: true; readonly ok: true; readonly value: T; readonly owner: ViewOperationOwner}
  | {readonly owned: true; readonly ok: false; readonly error: unknown; readonly owner: ViewOperationOwner}
  | {readonly owned: false; readonly ok: true; readonly value: T}
  | {readonly owned: false; readonly ok: false; readonly error: unknown};

/**
 * Runs one destructive per-view operation under captured view ownership.
 *
 * The owner is captured after the optional entry invalidation. After the await,
 * only an operation that still owns the view completes it: when `invalidateOn`
 * says so the view is reset once more (dropping snapshots started meanwhile)
 * and the returned owner is the new incarnation, for the caller's cache writes
 * and pure React-updater checks. A disposed, reopened or newly attached view
 * yields `owned: false`, and the caller must leave that view's lifecycle,
 * caches and transcript state alone. `owned` describes this settlement only:
 * the caller re-checks it on resumption with `currentViewOperationOwner`.
 */
export async function runOwnedViewOperation<T>(params: {
  readonly lifecycle: TranscriptLifecycle;
  readonly viewKey: string;
  readonly invalidateOnEntry: boolean;
  readonly perform: () => Promise<T>;
  readonly invalidateOn: (outcome: {readonly ok: true; readonly value: T} | {readonly ok: false}) => boolean;
}): Promise<OwnedViewOperationResult<T>> {
  const {lifecycle, viewKey, invalidateOnEntry, perform, invalidateOn} = params;
  const owner = lifecycle.beginViewOperation(viewKey, {invalidate: invalidateOnEntry});
  let outcome: {readonly ok: true; readonly value: T} | {readonly ok: false; readonly error: unknown};
  try {
    outcome = {ok: true, value: await perform()};
  } catch (error) {
    outcome = {ok: false, error};
  }
  if (!lifecycle.isViewOperationCurrent(owner)) {
    return outcome.ok
      ? {owned: false, ok: true, value: outcome.value}
      : {owned: false, ok: false, error: outcome.error};
  }
  const finalOwner = invalidateOn(outcome.ok ? outcome : {ok: false})
    ? lifecycle.completeViewOperation(owner) ?? owner
    : owner;
  return outcome.ok
    ? {owned: true, ok: true, value: outcome.value, owner: finalOwner}
    : {owned: true, ok: false, error: outcome.error, owner: finalOwner};
}

/**
 * The owner an awaiting caller may still act for when it resumes.
 *
 * `runOwnedViewOperation` reports ownership as of its own settlement; the
 * caller's `await` continuation runs in a later microtask, after which another
 * queued continuation may already have disposed, reopened or re-attached the
 * view. Only a result that was owned and whose final owner is still current at
 * the caller's resumption may touch the view; everything else is superseded.
 * Call this first on resumption, with no await before the view effects.
 */
export function currentViewOperationOwner<T>(
  lifecycle: TranscriptLifecycle,
  result: OwnedViewOperationResult<T>,
): ViewOperationOwner | undefined {
  return result.owned && lifecycle.isViewOperationCurrent(result.owner) ? result.owner : undefined;
}

export interface RunCleanupPlan {
  /** The settling stream still holds the view's controller slot and must release it. */
  readonly releaseController: boolean;
  /**
   * The lifecycle still owns the attempt, so the view's run state may be
   * finalized and refreshed. False for an invalidated (disposed/reset/replaced)
   * attempt: only the obsolete controller resource is released.
   */
  readonly finalizeView: boolean;
}

/**
 * Decides what a run stream's `finally` may do, recording the generic fallback
 * terminal only for the still-current attempt that has no specific terminal.
 */
export function settleRunCleanup(
  lifecycle: TranscriptLifecycle,
  params: {
    readonly viewKey: string;
    readonly attemptId: number;
    readonly controllerOwned: boolean;
    readonly aborted: boolean;
  },
): RunCleanupPlan {
  const {viewKey, attemptId, controllerOwned, aborted} = params;
  if (!controllerOwned) {
    return {releaseController: false, finalizeView: false};
  }
  if (!lifecycle.isAttemptCurrent(viewKey, attemptId)) {
    return {releaseController: true, finalizeView: false};
  }
  if (!lifecycle.hasTerminalForAttempt(viewKey, attemptId)) {
    lifecycle.noteRunTerminal(viewKey, attemptId, {
      outcome: aborted ? 'aborted' : 'unknown',
      retainPartialContent: true,
    });
  }
  return {releaseController: true, finalizeView: true};
}

/**
 * The lifecycle half of detaching a view's run. A detach naming a turn other
 * than the one this view streams, or than the view's current lifecycle attempt,
 * is ignored (returns false) so a stale observation cannot end a newer run; otherwise the active attempt's terminal is
 * recorded (never overwriting a specific one) and the caller detaches.
 */
export function noteDetachedRunTerminal(
  lifecycle: TranscriptLifecycle | undefined,
  activeTurnByView: ReadonlyMap<string, string>,
  viewKey: string,
  options?: {
    readonly turnId?: string;
    readonly outcome?: RunTerminalOutcome;
    readonly retainPartialContent?: boolean;
    /** Only actual server-end evidence; a plain detach leaves the server run going. */
    readonly serverEnded?: boolean;
  },
): boolean {
  if (options?.turnId !== undefined) {
    if (activeTurnByView.get(viewKey) !== options.turnId) {
      return false;
    }
    // The turn record outlives an invalidated attempt; a newer attempt (bound
    // to another turn or not bound yet) is not the run this observation ends.
    const activeAttempt = lifecycle?.getViewState(viewKey)?.activeAttempt;
    if (activeAttempt !== undefined && activeAttempt.turnId !== options.turnId) {
      return false;
    }
  }
  lifecycle?.noteRunTerminal(viewKey, undefined, {
    ...(options?.turnId === undefined ? {} : {turnId: options.turnId}),
    outcome: options?.outcome ?? 'unknown',
    retainPartialContent: options?.retainPartialContent ?? true,
    ...(options?.serverEnded === true ? {serverEnded: true} : {}),
  });
  return true;
}

/**
 * A run this view's current attempt had already established (a nonempty server turn bound to it) when a
 * negative observation, such as a "no active run" Stop, was issued. Absence observed before a start is
 * known to have registered says nothing about that start, so only this captured fact can make absence
 * server-end evidence.
 */
export interface EstablishedRunObservation {
  readonly attemptId: number;
  readonly turnId: string;
}

/** Captures the view's current attempt and its bound turn before issuing a negative observation; none when unbound. */
export function captureEstablishedRun(
  lifecycle: TranscriptLifecycle | undefined,
  viewKey: string,
): EstablishedRunObservation | undefined {
  if (lifecycle === undefined || !lifecycle.isViewRetained(viewKey)) {
    return undefined;
  }
  const attempt = lifecycle.getViewState(viewKey)?.activeAttempt;
  if (attempt?.turnId === undefined || attempt.turnId === '') {
    return undefined;
  }
  return {attemptId: attempt.attemptId, turnId: attempt.turnId};
}

/**
 * Whether an absence answer (Stop's "no active run") proves the run ended: only for a run established
 * before the request was issued, still the view's current attempt on the same turn when the answer is
 * consumed. A binding that arrives after issue, a replaced attempt or a disposed view yields false.
 */
export function absenceConfirmsEstablishedRun(
  lifecycle: TranscriptLifecycle | undefined,
  viewKey: string,
  observation: EstablishedRunObservation | undefined,
): boolean {
  if (lifecycle === undefined || observation === undefined) {
    return false;
  }
  return (
    lifecycle.isAttemptCurrent(viewKey, observation.attemptId) &&
    lifecycle.getViewState(viewKey)?.activeAttempt?.turnId === observation.turnId
  );
}

/**
 * Whether a settled submit stream is server-end evidence. A finished stream (done/completed) is the run's
 * own ending. An idle result is an absence observation: it counts only when this stream observed a valid
 * run frame (`attached`) and the owning attempt is bound to a turn; after an ambiguous start failure with
 * no run frame, idle may precede the start's registration.
 */
export function settledSubmitServerEnded(
  result: {readonly idle?: boolean; readonly attached?: boolean},
  boundTurnId: string | undefined,
): boolean {
  return result.idle !== true || (result.attached === true && boundTurnId !== undefined && boundTurnId !== '');
}

export interface QuietStreamTerminal {
  readonly viewKey: string;
  readonly turnId: string;
  readonly outcome: RunTerminalOutcome;
  readonly retainPartialContent: boolean;
  /** The poll named a recognized terminal status for the turn, not merely "not running". */
  readonly serverEnded: boolean;
}

function isRecognizedTerminalStatus(
  status: unknown,
): status is 'completed' | 'failed' | 'aborted' {
  return status === 'completed' || status === 'failed' || status === 'aborted';
}

/**
 * Which locally streamed runs a fresh poll proves finished, across every view
 * (focused or not). Only a server run with the same turn and a non-running
 * status ends a local run; its status maps to the terminal outcome. Only a
 * recognized terminal status is server-end evidence.
 */
export function planQuietStreamTerminals(
  activeTurnByView: Iterable<readonly [string, string]>,
  serverRunFor: (viewKey: string) => SessionRunState | undefined,
): QuietStreamTerminal[] {
  const ended: QuietStreamTerminal[] = [];
  for (const [viewKey, turnId] of activeTurnByView) {
    const serverRun = serverRunFor(viewKey);
    if (!snapshotEndsLocalRun(turnId, serverRun)) {
      continue;
    }
    const status = serverRun?.status;
    const serverEnded = isRecognizedTerminalStatus(status);
    const outcome: RunTerminalOutcome = serverEnded ? status : 'unknown';
    ended.push({viewKey, turnId, outcome, retainPartialContent: outcome !== 'completed' && outcome !== 'failed', serverEnded});
  }
  return ended;
}

/**
 * Locally ended runs (`TranscriptLifecycle.unconfirmedServerEndTurns`) that a fresh poll now reports
 * with a recognized terminal status for the same turn: later server-end evidence for
 * `TranscriptLifecycle.confirmRunServerEnd`. A running, missing, other-turn or unrecognized status confirms nothing.
 */
export function planServerEndConfirmations(
  unconfirmedTurns: Iterable<readonly [string, string]>,
  serverRunFor: (viewKey: string) => SessionRunState | undefined,
): Array<readonly [string, string]> {
  const confirmed: Array<readonly [string, string]> = [];
  for (const [viewKey, turnId] of unconfirmedTurns) {
    const serverRun = serverRunFor(viewKey);
    if (serverRun?.turn_id === turnId && isRecognizedTerminalStatus(serverRun.status)) {
      confirmed.push([viewKey, turnId]);
    }
  }
  return confirmed;
}

/**
 * Drains the queued per-view transcript requests once, sequentially. A failure
 * of one view (snapshot or history) is reported for that view and the drain
 * continues with the others, so a failing view cannot starve a retained view's
 * attach/terminal snapshot. A failed view stays unacknowledged and is retried
 * only by a later configured or explicit refresh. Cancellation stops the drain.
 */
export async function drainRequestedTranscripts<TRequest>(
  pending: Map<string, TRequest>,
  load: (request: TRequest) => Promise<void>,
  options: {
    readonly isCancelled: () => boolean;
    readonly onError: (error: unknown, request: TRequest) => void;
  },
): Promise<void> {
  const requests = [...pending.values()];
  pending.clear();
  for (const request of requests) {
    if (options.isCancelled()) {
      return;
    }
    try {
      await load(request);
    } catch (error) {
      if (!options.isCancelled()) {
        options.onError(error, request);
      }
    }
  }
}
