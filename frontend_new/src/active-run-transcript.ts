/**
 * @file active-run-transcript.ts
 * @input Unsuppressed canonical transcript messages, live assistant message snapshot, owned turn identity, and explicit settled/handoff preconditions
 * @output Non-destructive assistant-row suppression, metadata-free whole-live coverage proof, and terminal canonical handoff gate
 * @position Step 14 safe active-tail suppression & coverage predicates, consumed since Step 17 by
 *   `assistant-presentation.ts` (render selection and final handoff)
 *
 * Preconditions & contracts for consumers:
 * - The legacy 2-argument `suppressAttachedRunTranscriptTail(messages, hasLiveAttachedRun)`
 *   conservatively returns `messages` unmodified because a bare boolean carries no turn or
 *   contribution identity proof; callers must supply explicit `ActiveRunEvidence`.
 * - Row suppression filters ONLY `sender === 'assistant'` rows positively correlated to the
 *   live run via validated `ui.turnId` or complete valid `responseIds` covered by the live
 *   message's complete valid `responseIds`, preserving user/system/prior-assistant rows and order.
 * - `isLiveAssistantMessageCovered` MUST be evaluated against **unsuppressed canonical rows**,
 *   never the already-filtered display list, and requires:
 *   1. Explicit `isLiveSettled: true` and `hasUnrepresentedActiveContent !== true` (and not `status: 'streaming'`);
 *   2. Nonempty valid `liveMessage.responseIds` (metadata-free, all-or-nothing);
 *   3. Every live response ID present in the union of trustworthy `responseIds` across persisted
 *      assistant rows (without conflicting `turnId`).
 *   Optional `ui` metadata, `turnId`, `message.id`, and `steps` alone never prove whole-live coverage.
 */

import {
  parseDeliveredAt,
  parseMessageResponseIds,
  parseMessageUI,
  type WebUiMessageUI,
} from './message-annotations.ts';
import type {RunTerminalOutcome} from './transcript-snapshot-state.ts';

export interface SenderMessage {
  sender: string;
}

export interface ActiveTranscriptMessage extends SenderMessage {
  readonly id?: string;
  readonly status?: 'streaming' | 'complete';
  readonly ui?: WebUiMessageUI | unknown;
  readonly responseIds?: readonly string[] | unknown;
  /** The server's whole-turn delivery time, when this message carries the proof. */
  readonly deliveredAt?: string | unknown;
}

export interface ActiveRunEvidence<
  LiveMessage extends ActiveTranscriptMessage = ActiveTranscriptMessage,
> {
  /** Owned run server turn ID, when known. */
  readonly ownedTurnId?: string | null;
  /** Corresponding live assistant message snapshot, or null/undefined when not yet available. */
  readonly liveMessage: LiveMessage | null | undefined;
}

export interface FilterAttachedRunRowsOptions<
  LiveMessage extends ActiveTranscriptMessage = ActiveTranscriptMessage,
> extends ActiveRunEvidence<LiveMessage> {
  readonly hasLiveAttachedRun: boolean;
}

export interface LiveCoverageOptions {
  /**
   * Explicit caller precondition confirming the live message is settled (no open
   * streaming step and no unattributed deltas/parts since the latest provenance snapshot).
   * Defaults conservatively to `false`.
   */
  readonly isLiveSettled?: boolean;
  /**
   * Explicit flag when live content has grown/changed without updated complete
   * `responseIds` attribution. When `true`, whole-live coverage is always `false`.
   */
  readonly hasUnrepresentedActiveContent?: boolean;
  /** Optional owned server turn ID; conflicting `turnId` values block correlation. */
  readonly ownedTurnId?: string | null;
}

export interface LiveAssistantHandoffInput {
  /**
   * Whether a fresh full snapshot begun after **confirmed server end** of the owned run was applied
   * (`SnapshotApplyResult.satisfiesServerEndBarrier`). A local-terminal barrier alone does not qualify.
   */
  readonly postTerminalSnapshotApplied: boolean;
  /** Caller-declared terminal outcome of the owned run. */
  readonly outcome: RunTerminalOutcome;
  /** Caller-declared guard for failed/uncommitted partial live content that must stay visible. */
  readonly hasUncommittedPartialContent: boolean;
  /**
   * Result of `isLiveAssistantMessageCovered` over unsuppressed canonical rows. Positive coverage retires
   * the live message even when `hasUncommittedPartialContent` is set.
   */
  readonly coveredByCanonical?: boolean;
}

export interface LiveAssistantHandoffDecision {
  readonly shouldRetireLiveMessage: boolean;
  readonly retainLivePartial: boolean;
  readonly reason:
    | 'uncommitted_partial_retained'
    | 'canonical_response_coverage'
    | 'post_terminal_canonical_barrier'
    | 'awaiting_proof_or_barrier';
}

function nonemptyString(value: unknown): string | undefined {
  return typeof value === 'string' && value.length > 0 ? value : undefined;
}

function resolveEffectiveTurnId(
  ownedTurnId: string | null | undefined,
  liveMessage: ActiveTranscriptMessage,
): {valid: boolean; turnId?: string} {
  const explicitTurnId = nonemptyString(ownedTurnId);
  const liveUiTurnId = parseMessageUI(liveMessage.ui)?.turnId;
  if (
    explicitTurnId !== undefined &&
    liveUiTurnId !== undefined &&
    explicitTurnId !== liveUiTurnId
  ) {
    return {valid: false};
  }
  return {valid: true, turnId: explicitTurnId ?? liveUiTurnId};
}

/**
 * Legacy-compatible wrapper. When called with only `(messages, hasLiveAttachedRun)`
 * without explicit `evidence`, conservatively returns the full `messages` array
 * without slicing behind any user message.
 */
export function suppressAttachedRunTranscriptTail<
  Message extends ActiveTranscriptMessage,
  LiveMessage extends ActiveTranscriptMessage = ActiveTranscriptMessage,
>(
  messages: readonly Message[],
  hasLiveAttachedRun: boolean,
  evidence?: ActiveRunEvidence<LiveMessage>,
): readonly Message[] {
  if (!hasLiveAttachedRun || evidence === undefined) {
    return messages;
  }
  return filterAttachedRunAssistantRows(messages, {
    hasLiveAttachedRun,
    ownedTurnId: evidence.ownedTurnId,
    liveMessage: evidence.liveMessage,
  });
}

/**
 * Suppresses ONLY persisted assistant rows positively correlated to the live run
 * while a live assistant snapshot actually exists. Preserves user rows, system rows,
 * unmatched prior assistants, and source order.
 */
export function filterAttachedRunAssistantRows<
  Message extends ActiveTranscriptMessage,
  LiveMessage extends ActiveTranscriptMessage = ActiveTranscriptMessage,
>(
  messages: readonly Message[],
  options: FilterAttachedRunRowsOptions<LiveMessage>,
): readonly Message[] {
  if (!options.hasLiveAttachedRun || options.liveMessage == null) {
    return messages;
  }

  const turnResolution = resolveEffectiveTurnId(options.ownedTurnId, options.liveMessage);
  if (!turnResolution.valid) {
    return messages;
  }
  const effectiveTurnId = turnResolution.turnId;

  const liveResponseIds = parseMessageResponseIds(options.liveMessage.responseIds);
  const liveResponseIdSet =
    liveResponseIds === undefined ? undefined : new Set<string>(liveResponseIds);

  if (effectiveTurnId === undefined && liveResponseIdSet === undefined) {
    return messages;
  }

  let suppressedAny = false;
  const filtered: Message[] = [];

  for (const row of messages) {
    if (row.sender !== 'assistant') {
      filtered.push(row);
      continue;
    }

    const rowTurnId = parseMessageUI(row.ui)?.turnId;
    if (effectiveTurnId !== undefined && rowTurnId === effectiveTurnId) {
      suppressedAny = true;
      continue;
    }

    const turnConflict =
      effectiveTurnId !== undefined &&
      rowTurnId !== undefined &&
      rowTurnId !== effectiveTurnId;
    if (!turnConflict && liveResponseIdSet !== undefined) {
      const rowResponseIds = parseMessageResponseIds(row.responseIds);
      if (
        rowResponseIds !== undefined &&
        rowResponseIds.every(id => liveResponseIdSet.has(id))
      ) {
        suppressedAny = true;
        continue;
      }
    }

    filtered.push(row);
  }

  return suppressedAny ? filtered : messages;
}

/**
 * Proves whether an entire live assistant message is represented by the union of
 * trustworthy `responseIds` across **unsuppressed canonical rows**, with no
 * unrepresented active content.
 */
export function isLiveAssistantMessageCovered<
  Message extends ActiveTranscriptMessage,
  LiveMessage extends ActiveTranscriptMessage = ActiveTranscriptMessage,
>(
  unsuppressedMessages: readonly Message[],
  liveMessage: LiveMessage | null | undefined,
  options?: LiveCoverageOptions,
): boolean {
  if (liveMessage == null) {
    return false;
  }
  if (options?.isLiveSettled !== true || options?.hasUnrepresentedActiveContent === true) {
    return false;
  }
  if (liveMessage.status === 'streaming') {
    return false;
  }

  const turnResolution = resolveEffectiveTurnId(options.ownedTurnId, liveMessage);
  if (!turnResolution.valid) {
    return false;
  }
  const effectiveTurnId = turnResolution.turnId;

  const liveResponseIds = parseMessageResponseIds(liveMessage.responseIds);
  if (liveResponseIds === undefined) {
    return false;
  }

  const coveredIds = new Set<string>();
  for (const row of unsuppressedMessages) {
    if (row.sender !== 'assistant') {
      continue;
    }
    const rowTurnId = parseMessageUI(row.ui)?.turnId;
    if (
      effectiveTurnId !== undefined &&
      rowTurnId !== undefined &&
      rowTurnId !== effectiveTurnId
    ) {
      continue;
    }
    const rowResponseIds = parseMessageResponseIds(row.responseIds);
    if (rowResponseIds === undefined) {
      continue;
    }
    for (const id of rowResponseIds) {
      coveredIds.add(id);
    }
  }

  return liveResponseIds.every(id => coveredIds.has(id));
}

/**
 * Whether the settled live message holds the whole-turn delivery proof that a canonical row attributable
 * to its turn (exact `ui.turnId`) does not carry yet: the row is the older, pre-success projection. While
 * it is, the one owned terminal message stays the representation; a fresh row with the fact replaces it.
 * A row without turn attribution (legacy, metadata off, ambiguous) is never waited for.
 */
export function liveAwaitsCanonicalDelivery<
  Message extends ActiveTranscriptMessage,
  LiveMessage extends ActiveTranscriptMessage = ActiveTranscriptMessage,
>(
  canonical: readonly Message[],
  liveMessage: LiveMessage | null | undefined,
  ownedTurnId?: string | null,
): boolean {
  if (
    liveMessage == null ||
    liveMessage.sender !== 'assistant' ||
    liveMessage.status === 'streaming' ||
    parseDeliveredAt(liveMessage.deliveredAt) === undefined
  ) {
    return false;
  }
  const turn = resolveEffectiveTurnId(ownedTurnId, liveMessage);
  if (!turn.valid || turn.turnId === undefined) {
    return false;
  }
  return canonical.some(
    row =>
      row.sender === 'assistant' &&
      parseMessageUI(row.ui)?.turnId === turn.turnId &&
      parseDeliveredAt(row.deliveredAt) === undefined,
  );
}

/**
 * Exposes the terminal canonical handoff gate independently of optional metadata,
 * preserving uncommitted partial live content instead of unconditionally deleting it unless whole-live
 * coverage proves it persisted. A completed, failed (a failed run is a completed turn) or unknown outcome
 * hands off at the post-terminal canonical barrier; aborted and disconnected outcomes keep their partial.
 */
export function canHandoffLiveAssistantToCanonical(
  input: LiveAssistantHandoffInput,
): LiveAssistantHandoffDecision {
  // Whole-live coverage proves every represented contribution is persisted, so the pessimistic partial
  // flag does not veto it; without that proof the partial stays.
  if (input.coveredByCanonical === true) {
    return {
      shouldRetireLiveMessage: true,
      retainLivePartial: false,
      reason: 'canonical_response_coverage',
    };
  }
  if (input.hasUncommittedPartialContent) {
    return {
      shouldRetireLiveMessage: false,
      retainLivePartial: true,
      reason: 'uncommitted_partial_retained',
    };
  }
  if (
    input.postTerminalSnapshotApplied &&
    (input.outcome === 'completed' || input.outcome === 'failed' || input.outcome === 'unknown')
  ) {
    return {
      shouldRetireLiveMessage: true,
      retainLivePartial: false,
      reason: 'post_terminal_canonical_barrier',
    };
  }
  const retainPartial =
    input.outcome !== 'completed' && input.outcome !== 'failed' && input.outcome !== 'unknown';
  return {
    shouldRetireLiveMessage: false,
    retainLivePartial: retainPartial,
    reason: 'awaiting_proof_or_barrier',
  };
}
