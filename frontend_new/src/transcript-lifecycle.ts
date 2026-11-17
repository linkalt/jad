/**
 * @file transcript-lifecycle.ts
 * @input Per-view run lifecycle events, snapshot ETags, retention checks, and async snapshot/history loaders
 * @output Single-owner TranscriptLifecycle coordinator and executeTranscriptSnapshot orchestration consumed by App
 * @position Step 15 lifecycle/ticket/ETag/refresh integration seam (exposes Step 16 merge/handoff state)
 */

import type {ConditionalResult} from './api.ts';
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

  return {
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
