import {useMemo} from 'react';
import type {ChatToolCallItem} from '@astryxdesign/core';
import type {SessionRunFailure, WebUiMessage, WebUiPart} from './api';
import {selectAssistantRender, type AssistantPresentation} from './assistant-presentation';
import {useTranscriptWindow} from './components/TranscriptWindow';
import appConfig from './config.json';
import {historyMessagesFor, type HistoryBlocks} from './history-blocks';
import {mergePendingOverlays, type PendingPresentationState} from './pending-input-integration';
import {recentUserTexts} from './input-history';
import {placeRunFailures} from './run-failures';
import {latestToolCallMessage} from './transcript-facts';
import {parseMessageUI} from './message-annotations';
import {resolveAssistantTurnModels, resolveLiveAssistantModel} from './turn-model-attribution';

type TranscriptMessage = Omit<WebUiMessage, 'parts'> & {
  parts?: WebUiPart[];
  tools?: ChatToolCallItem[];
};

/**
 * Everything App derives from the active view's message arrays.
 *
 * It lives outside App on purpose: V8 gives all closures of one render a single
 * context, and a variable any closure reads is kept in it. Callbacks that React
 * keeps across renders then pin the context of the render that made them, and
 * with it the message arrays of whichever view was active at that time — so an
 * evicted view's transcript stayed in memory. Here the arrays belong to this
 * hook's own scope, and App only receives the results.
 */
export function useActiveTranscript<Message extends TranscriptMessage>({
  threads,
  pendingInputs,
  historyBlocks,
  viewKey,
  failures,
  isRunning,
  assistantPresentation,
}: {
  threads: Readonly<Record<string, Message[]>>;
  pendingInputs?: PendingPresentationState<Message>;
  historyBlocks: HistoryBlocks<Message>;
  viewKey: string;
  failures: readonly SessionRunFailure[] | undefined;
  isRunning: boolean;
  assistantPresentation: AssistantPresentation | undefined;
}) {
  const canonicalMessages = threads[viewKey] ?? [];
  const pendingView = pendingInputs?.[viewKey];
  // Local bubbles join the canonical rows only here, so a snapshot never overwrites them and they never
  // become canonical data.
  const threadMessages = useMemo(
    () => mergePendingOverlays(canonicalMessages, pendingView),
    [canonicalMessages, pendingView],
  );
  // The owned assistant presentation: coverage is judged on the unsuppressed canonical rows; only the
  // assistant rows the shown live message stands for are suppressed (overlays are never assistant rows).
  const assistant = useMemo(
    () => selectAssistantRender(canonicalMessages, threadMessages, assistantPresentation),
    [canonicalMessages, threadMessages, assistantPresentation],
  );
  // The history block renders ahead of the transcript: it holds the turns a
  // compaction removed, which are older than everything the transcript carries.
  const block = historyMessagesFor(historyBlocks, viewKey);
  const messages = useMemo(
    () => (block === undefined ? threadMessages : [...block, ...threadMessages]),
    [threadMessages, block],
  );
  const transcriptMessages = useMemo(
    () => (block === undefined ? assistant.rows : [...block, ...assistant.rows]),
    [assistant.rows, block],
  );
  const {visibleMessages, hiddenCount, revealEarlier} = useTranscriptWindow({
    messages: transcriptMessages,
    sessionId: viewKey,
    initialCount: appConfig.transcript_window_messages,
    pageSize: appConfig.transcript_window_page_messages,
  });
  const placedFailures = useMemo(
    () => placeRunFailures(failures, visibleMessages.map(message => message.id)),
    [failures, visibleMessages],
  );
  const presentedMessage: WebUiMessage | null = assistantPresentation?.message ?? null;
  const liveToolParts = useMemo(() => {
    if (isRunning && !presentedMessage) {
      return null;
    }
    const sourceMessage = presentedMessage ?? latestToolCallMessage(messages);
    return sourceMessage?.parts ?? null;
  }, [isRunning, messages, presentedMessage]);

  // The recorded model of each turn, read from the unwindowed rows: the user row that carries it can lie
  // outside the tail window the assistant row is rendered in.
  const assistantModels = useMemo(() => resolveAssistantTurnModels(messages), [messages]);
  const liveModel = useMemo(() => {
    if (assistantPresentation === undefined || assistantPresentation.notice === true) {
      return undefined;
    }
    const ownedTurnId = assistantPresentation.turnId;
    const messageTurnId = parseMessageUI(assistant.liveMessage?.ui ?? assistantPresentation.message?.ui)?.turnId;
    if (ownedTurnId !== undefined && messageTurnId !== undefined && ownedTurnId !== messageTurnId) {
      return undefined;
    }
    return resolveLiveAssistantModel(messages, ownedTurnId ?? messageTurnId);
  }, [assistant.liveMessage, assistantPresentation, messages]);

  const inputHistory = useMemo(
    () => recentUserTexts(messages, appConfig.composer_input_history_size),
    [messages],
  );

  return {
    inputHistory,
    visibleMessages,
    hiddenCount,
    revealEarlier,
    placedFailures,
    assistantModels,
    liveModel,
    liveMessage: assistant.liveMessage,
    liveCovered: assistant.covered,
    liveToolParts,
  };
}
