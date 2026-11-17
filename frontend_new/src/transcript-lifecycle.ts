/**
 * @file transcript-lifecycle.ts
 * @input Per-view run lifecycle events, snapshot ETags, retention checks, and async snapshot/history loaders
 * @output Single-owner TranscriptLifecycle coordinator, executeTranscriptSnapshot orchestration, and the
 *   destructive-operation, run-cleanup, detach, quiet-stream and transcript-drain seams consumed by App
 * @position Step 15 lifecycle/ticket/ETag/refresh integration seam (exposes Step 16 merge/handoff state)
 */

import type {ConditionalResult, SessionRunState} from './api.ts';
import {snapshotEndsLocalRun} from './session-run-status.ts';
import {forgetSnapshotEtags, rememberSnapshotEtag} from './snapshot-etags.ts';
import {
  EMPTY_TRANSCRIPT_SNAPSHOT_STATE,
  applySnapshotSuccess,
  beginRunAttempt,
  beginSnapshotRequest,
  bindRunTurnId,
  completeSnapshotNonSuccess,
  disposeView,
  isSnapshotTicketCurrent,
  needsUnconditionalSnapshot,
  noteRunTerminal,
  resetView,
  type BeginRunAttemptResult,
  type BindRunTurnIdResult,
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
  readonly shouldSkip: () => boolean;
  readonly lookUpHistory: () => Promise<void>;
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
    },
  ): TerminalBarrierResult;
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
}

export function createTranscriptLifecycle(
  options: TranscriptLifecycleOptions,
): TranscriptLifecycle {
  let state: TranscriptSnapshotState = EMPTY_TRANSCRIPT_SNAPSHOT_STATE;
  const etags = options.etags ?? new Map<string, string>();
  const lastAppliedByView = new Map<string, SnapshotApplyResult>();

  const isRetained = (viewKey: string): boolean => options.isViewRetained(viewKey);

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
        // refresh when the barrier's initial refresh was already dispatched.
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
      if (result.clearEtag) {
        etags.delete(viewKey);
      }
      if (result.requestRefresh && isRetained(viewKey)) {
        options.onRequestRefresh?.(viewKey);
      }
      return result;
    },

    resetView(viewKey) {
      state = resetView(state, viewKey);
      etags.delete(viewKey);
      lastAppliedByView.delete(viewKey);
    },

    disposeViews(viewKeys) {
      for (const key of viewKeys) {
        state = disposeView(state, key);
        lastAppliedByView.delete(key);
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
    shouldSkip,
    lookUpHistory,
    fetchSnapshot,
    prepareHistory,
    commitSnapshot,
  } = params;

  if (isCancelled() || !lifecycle.isViewRetained(viewKey)) {
    return {applied: false};
  }
  if (shouldSkip()) {
    await lookUpHistory();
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
  });
  return true;
}

export interface QuietStreamTerminal {
  readonly viewKey: string;
  readonly turnId: string;
  readonly outcome: RunTerminalOutcome;
  readonly retainPartialContent: boolean;
}

/**
 * Which locally streamed runs a fresh poll proves finished, across every view
 * (focused or not). Only a server run with the same turn and a non-running
 * status ends a local run; its status maps to the terminal outcome.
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
    const outcome: RunTerminalOutcome =
      status === 'completed' || status === 'failed' || status === 'aborted' ? status : 'unknown';
    ended.push({viewKey, turnId, outcome, retainPartialContent: outcome !== 'completed'});
  }
  return ended;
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
