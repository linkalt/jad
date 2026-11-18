/**
 * @file assistant-presentation.ts
 * @input Lifecycle attempt/reset/dispose ops, owned live run frames (full message, delta, part, final result),
 *   canonical snapshot publications with the view's recorded terminal and server-end barrier
 * @output Per-view owned assistant presentation, its render selection over canonical rows and its final handoff
 * @position Step 17 assistant half of the App adapter beside `pending-input-integration.ts`; the predicates it
 *   consumes live in `active-run-transcript.ts`, attempts/terminals/barriers in `TranscriptLifecycle`
 *
 * Presentation contract:
 * - One record per view, owned by one lifecycle run attempt. Only a lifecycle `attempt` op creates or replaces
 *   it; `clear` (reset/disposal) removes it. Every other op names its attempt and changes nothing for another
 *   attempt or a missing record, so a queued frame of an old attempt can never recreate, overwrite or erase
 *   a newer owner's content. Ops run in React updater queue order.
 * - The record is a presentation, never a canonical row: canonical rows stay in App's threads.
 * - Controller release (cleanup, detach, stop, poll terminal) does not touch the record. Only a canonical
 *   publication of the view's ended attempt retires it, when either the published rows wholly cover the
 *   settled live message or the snapshot began after confirmed server end and the run ended cleanly
 *   (`canHandoffLiveAssistantToCanonical`). A new attempt, reset or disposal replaces/clears it.
 * - `revision` counts content changes; `settledRevision` is the revision a full non-streaming message set.
 *   Any later delta/part makes the settlement (and its `responseIds`) stale until the next full message.
 * - `terminalRevision` is the revision the lifecycle's terminal for this attempt witnessed (its `terminal` op,
 *   emitted once when the terminal is first recorded, in updater order after the content it ended on). A clean
 *   terminal permits the terminal-only handoff for that revision only: any later delta, part or full message
 *   is content the terminal never saw, so it counts as uncommitted partial content and only whole-live
 *   coverage of its own settled revision can retire it. Server-end confirmation, publication, render and
 *   list/page/hydration writes never stamp or refresh this permission.
 */

import {
  canHandoffLiveAssistantToCanonical,
  filterAttachedRunAssistantRows,
  isLiveAssistantMessageCovered,
  type ActiveTranscriptMessage,
} from './active-run-transcript.ts';
import type {WebUiMessage, WebUiPart} from './api.ts';
import {parseMessageUI} from './message-annotations.ts';
import {applyPart, applyPartDelta} from './messagePatch.ts';
import type {PendingPresentationOp} from './pending-input-integration.ts';
import type {RunTerminalOutcome} from './transcript-snapshot-state.ts';

export interface AssistantPresentation {
  /** Lifecycle run attempt that owns this record. */
  readonly attemptId: number;
  /** Server turn the attempt is bound to, once known. */
  readonly turnId?: string;
  /** Latest live assistant message; null until the run sends one. */
  readonly message: WebUiMessage | null;
  /** Bumped by every content change of `message`. */
  readonly revision: number;
  /** Revision set by a full non-streaming message; equal to `revision` only while nothing changed since. */
  readonly settledRevision?: number;
  /** Revision the attempt's recorded terminal witnessed; equal to `revision` only while nothing changed since. */
  readonly terminalRevision?: number;
  /** `message` is the presentation-only notice of a run that completed without text; it has no provenance. */
  readonly notice?: true;
}

export type AssistantPresentationState = Readonly<Record<string, AssistantPresentation>>;

export const EMPTY_ASSISTANT_PRESENTATION: AssistantPresentationState = {};

/** The view's recorded terminal (`TranscriptLifecycle` `lastTerminal`) when a snapshot was committed. */
export interface AssistantHandoffTerminal {
  readonly attemptId: number;
  readonly outcome: RunTerminalOutcome;
  readonly retainPartialContent: boolean;
}

export type AssistantPresentationOp =
  | {readonly kind: 'bind'; readonly viewKey: string; readonly attemptId: number; readonly turnId: string}
  /** A full live message (stream `message`/`completed` frame or the settled stream's final message). */
  | {readonly kind: 'message'; readonly viewKey: string; readonly attemptId: number; readonly message: WebUiMessage}
  | {
      readonly kind: 'delta';
      readonly viewKey: string;
      readonly attemptId: number;
      readonly messageId: string;
      readonly index: number;
      readonly append: string;
    }
  | {
      readonly kind: 'part';
      readonly viewKey: string;
      readonly attemptId: number;
      readonly messageId: string;
      readonly index: number;
      readonly part: WebUiPart;
    }
  /** A completed run without a final message: shown only while the record has no content of its own. */
  | {readonly kind: 'notice'; readonly viewKey: string; readonly attemptId: number; readonly message: WebUiMessage}
  | {
      readonly kind: 'canonical';
      readonly viewKey: string;
      /** The snapshot's canonical rows, unsuppressed, as written to threads. */
      readonly messages: readonly ActiveTranscriptMessage[];
      /** The view's recorded terminal at commit; absent while no attempt has ended. */
      readonly terminal?: AssistantHandoffTerminal;
      /** `SnapshotApplyResult.satisfiesServerEndBarrier`: the request began after confirmed server end. */
      readonly satisfiesServerEndBarrier: boolean;
      /** The snapshot commit's shared publication decision, the same one the threads write uses. */
      readonly isPublished: () => boolean;
    };

function owned(
  state: AssistantPresentationState,
  viewKey: string,
  attemptId: number,
): AssistantPresentation | undefined {
  const record = state[viewKey];
  return record?.attemptId === attemptId ? record : undefined;
}

function withRecord(
  state: AssistantPresentationState,
  viewKey: string,
  record: AssistantPresentation,
): AssistantPresentationState {
  return {...state, [viewKey]: record};
}

function withoutRecord(state: AssistantPresentationState, viewKey: string): AssistantPresentationState {
  if (!Object.prototype.hasOwnProperty.call(state, viewKey)) {
    return state;
  }
  const next = {...state};
  delete next[viewKey];
  return next;
}

function withContent(record: AssistantPresentation, message: WebUiMessage, settles: boolean): AssistantPresentation {
  const revision = record.revision + 1;
  const {notice: _notice, settledRevision: _settled, ...rest} = record;
  return {
    ...rest,
    message,
    revision,
    ...(settles ? {settledRevision: revision} : {}),
  };
}

/**
 * The lifecycle's own ops: a new attempt replaces the record, reset/disposal removes it, and the attempt's
 * first recorded terminal stamps the revision it witnessed.
 */
export function applyLifecycleOpToAssistant(
  state: AssistantPresentationState,
  op: PendingPresentationOp,
): AssistantPresentationState {
  switch (op.kind) {
    case 'clear':
      return withoutRecord(state, op.viewKey);
    case 'attempt':
      return withRecord(state, op.viewKey, {
        attemptId: op.attemptId,
        ...(op.turnId === undefined ? {} : {turnId: op.turnId}),
        message: null,
        revision: 0,
      });
    case 'terminal': {
      // First record only: the lifecycle records one terminal per attempt, and nothing re-arms the permission.
      const record = owned(state, op.viewKey, op.attemptId);
      if (record === undefined || record.terminalRevision !== undefined) {
        return state;
      }
      return withRecord(state, op.viewKey, {...record, terminalRevision: record.revision});
    }
    default:
      return state;
  }
}

/** Whether a canonical publication retires the record: see the file contract. */
export function shouldRetireAssistantPresentation(
  record: AssistantPresentation,
  op: Extract<AssistantPresentationOp, {kind: 'canonical'}>,
): boolean {
  const terminal = op.terminal;
  // Only an ended attempt hands off; a running one may still contribute.
  if (terminal === undefined || terminal.attemptId !== record.attemptId) {
    return false;
  }
  if (record.message === null) {
    return true;
  }
  const settled = record.settledRevision === record.revision;
  const covered =
    record.notice !== true &&
    isLiveAssistantMessageCovered(op.messages, record.message, {
      isLiveSettled: settled,
      hasUnrepresentedActiveContent: !settled,
      ownedTurnId: record.turnId ?? null,
    });
  // Content the terminal did not witness is unproven by it, whatever its clean flag says.
  const witnessed = record.terminalRevision === record.revision;
  return canHandoffLiveAssistantToCanonical({
    postTerminalSnapshotApplied: op.satisfiesServerEndBarrier,
    outcome: terminal.outcome,
    // A notice stands for no content at all, so nothing of it can be lost.
    hasUncommittedPartialContent: record.notice !== true && (terminal.retainPartialContent || !witnessed),
    coveredByCanonical: covered,
  }).shouldRetireLiveMessage;
}

/** Pure presentation transition for one op; safe to run (and re-run) inside a React updater. */
export function applyAssistantPresentationOp(
  state: AssistantPresentationState,
  op: AssistantPresentationOp,
): AssistantPresentationState {
  if (op.kind === 'canonical') {
    const record = state[op.viewKey];
    if (record === undefined || !shouldRetireAssistantPresentation(record, op) || !op.isPublished()) {
      return state;
    }
    return withoutRecord(state, op.viewKey);
  }
  const record = owned(state, op.viewKey, op.attemptId);
  if (record === undefined) {
    return state;
  }
  switch (op.kind) {
    case 'bind':
      return record.turnId === op.turnId ? state : withRecord(state, op.viewKey, {...record, turnId: op.turnId});
    case 'message':
      return withRecord(state, op.viewKey, withContent(record, op.message, op.message.status !== 'streaming'));
    case 'notice':
      if (record.message !== null) {
        return state;
      }
      return withRecord(state, op.viewKey, {...withContent(record, op.message, false), notice: true});
    case 'delta':
    case 'part': {
      const message = record.message;
      if (message === null || record.notice === true || message.id !== op.messageId) {
        return state;
      }
      const next =
        op.kind === 'delta'
          ? applyPartDelta(message, op.index, op.append)
          : applyPart(message, op.index, op.part);
      return next === message ? state : withRecord(state, op.viewKey, withContent(record, next, false));
    }
  }
}

export interface AssistantRenderSelection<M> {
  /** The rows to show: `rows` with only assistant rows matching the shown live message suppressed. */
  readonly rows: readonly M[];
  /** The live assistant row to show, or null when there is none or canonical rows cover it. */
  readonly liveMessage: WebUiMessage | null;
  /** A live message exists but its current settled revision is wholly covered by canonical rows. */
  readonly covered: boolean;
  /**
   * The synthetic "working" placeholder is redundant: no live message is shown, and the canonical rows already
   * carry an assistant row positively identified as the active run's. Never true for a real live message.
   */
  readonly placeholderCovered: boolean;
}

/** Whether a canonical assistant row carries the validated `ui.turnId` of the active run. */
function hasCanonicalAssistantForTurn(
  canonical: readonly ActiveTranscriptMessage[],
  turnId: string | undefined,
): boolean {
  if (turnId === undefined || turnId === '') {
    return false;
  }
  return canonical.some(row => row.sender === 'assistant' && parseMessageUI(row.ui)?.turnId === turnId);
}

/**
 * What a pane shows for its assistant presentation. Coverage is judged against `canonical` (the view's
 * unsuppressed canonical rows, before overlays, history and windowing); suppression applies to `rows`
 * (canonical rows with pending overlays merged, which are never assistant rows). A covered revision shows
 * the canonical rows instead, without retiring the record, so a later contribution reappears.
 */
export function selectAssistantRender<M extends ActiveTranscriptMessage>(
  canonical: readonly ActiveTranscriptMessage[],
  rows: readonly M[],
  record: AssistantPresentation | undefined,
  activeTurnId?: string,
): AssistantRenderSelection<M> {
  const message = record?.message ?? null;
  if (record === undefined || message === null) {
    // No live content: the working placeholder only repeats a canonical row proven to be this run's. A record
    // already bound to another turn withholds the proof.
    const conflicting = record?.turnId !== undefined && record.turnId !== activeTurnId;
    return {
      rows,
      liveMessage: null,
      covered: false,
      placeholderCovered: !conflicting && hasCanonicalAssistantForTurn(canonical, activeTurnId),
    };
  }
  if (record.notice === true) {
    // No provenance: it stands beside the canonical rows and hides none of them.
    return {rows, liveMessage: message, covered: false, placeholderCovered: false};
  }
  const settled = record.settledRevision === record.revision;
  const ownedTurnId = record.turnId ?? null;
  if (
    isLiveAssistantMessageCovered(canonical, message, {
      isLiveSettled: settled,
      hasUnrepresentedActiveContent: !settled,
      ownedTurnId,
    })
  ) {
    return {rows, liveMessage: null, covered: true, placeholderCovered: false};
  }
  return {
    rows: filterAttachedRunAssistantRows(rows, {hasLiveAttachedRun: true, ownedTurnId, liveMessage: message}),
    liveMessage: message,
    covered: false,
    placeholderCovered: false,
  };
}
