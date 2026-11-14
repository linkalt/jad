/**
 * @file WaitMessagesPanel.tsx
 * @input The async wait's thread, draft and submit state from `App`, plus the pane's panel edge
 * @output The pane's right-edge panel for one async `wait` call's conversation
 * @position The reply surface for async waits, opened from the transcript's stop icon
 *
 * The panel is not the activity panel: that one shows a tool call's own result,
 * so an async wait's messages and its result would have to share one edge. This
 * panel shows only the conversation — what the agent said while it waited, and
 * the message the user sends back — and it belongs to one pane, so four panes
 * can hold four async conversations at once.
 *
 * Messages still travel the same three ways they always did: releasing a
 * stoppable wait (with the message, when there is one), steering a run that is
 * still going, and — once neither is possible — nothing at all: the panel then
 * turns its input off and keeps the thread readable, because a finished wait
 * has nothing left to stop or steer.
 */
import {useEffect, useState} from 'react';

import {Button, Card, StackItem, Text, TextArea, VStack} from '@astryxdesign/core';
import type {ResizableRegion} from '@astryxdesign/core/Resizable';

import type {WaitControlActive} from '../api';
import {
  formatWaitCountdown,
  validateWaitReleaseMessage,
  type WaitBoxViewState,
} from '../wait-controls';
import {FloatingPanel} from './FloatingPanel';
import {MarkdownText} from './MarkdownText';

/**
 * One message of the conversation, rendered as the transcript renders it.
 *
 * The agent writes its wait messages as markdown — emphasis, lists, code — so
 * showing them as plain text left the reader parsing the source. Headings start
 * deep because a card inside a panel is not a page.
 */
function MessageBody({text}: {text: string}) {
  return (
    <MarkdownText density="compact" contentWidth="100%" headingLevelStart={4}>
      {text}
    </MarkdownText>
  );
}

export interface WaitMessagesPanelProps {
  box: WaitBoxViewState;
  activeWait: WaitControlActive | undefined;
  /** Displayed messages for the selected async call (live or finalized). */
  callMessages?: string;
  maxMessageBytes: number;
  deadlineTickMs: number;
  /** Size and drag props from the pane's `useResizable`. */
  region: ResizableRegion;
  /** True with a single pane on screen: the panel takes the window's right edge. */
  isEdgeFixed?: boolean;
  onChangeDraft: (value: string) => void;
  onSubmitRelease: (waitId: string) => void;
  onSubmitSteer: () => void;
  onClose: () => void;
}

export function WaitMessagesPanel({
  box,
  activeWait,
  callMessages,
  maxMessageBytes,
  deadlineTickMs,
  region,
  isEdgeFixed,
  onChangeDraft,
  onSubmitRelease,
  onSubmitSteer,
  onClose,
}: WaitMessagesPanelProps) {
  const [now, setNow] = useState(() => Date.now());
  const [problem, setProblem] = useState<string | null>(null);
  const canStop = activeWait?.can_stop === true;
  const deadlineAt = activeWait?.deadline_at;

  useEffect(() => {
    setNow(Date.now());
    if (!canStop || deadlineAt === undefined) {
      return;
    }
    const timer = setInterval(() => setNow(Date.now()), deadlineTickMs);
    return () => clearInterval(timer);
  }, [canStop, deadlineAt, deadlineTickMs]);

  useEffect(() => {
    setProblem(null);
  }, [box.callId, box.waitId, box.draft]);

  // Escape closes the panel, the way it closes the activity panel.
  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented) {
        onClose();
      }
    };
    document.addEventListener('keydown', handleKeyDown);
    return () => document.removeEventListener('keydown', handleKeyDown);
  }, [onClose]);

  const hasActiveWait = canStop && activeWait !== undefined;
  /**
   * The box, not the run, says whether this conversation is open to a message.
   * A run can be busy with other tool calls long after the wait this panel
   * shows has settled; opening that finished conversation again must not hand
   * the user an input that acts on the busy turn.
   */
  const canMessage = box.canMessage;
  const countdown = hasActiveWait && deadlineAt !== undefined
    ? formatWaitCountdown(deadlineAt, now)
    : '';
  const statusLabel = hasActiveWait
    ? countdown
    : (canMessage ? 'Run active' : 'Wait finished');
  const guidanceText = hasActiveWait
    ? 'Stopping this wait lets the agent respond now. Background handles will keep running.'
    : canMessage
      ? 'The run is active. Send a message to steer the agent before its next step.'
      : 'This async wait has finished, so there is nothing left to stop or steer. You can still read the messages.';

  const resolvedReply = callMessages?.trim() || box.selectedMessages?.trim() || undefined;
  const threadHasSelectedReply =
    resolvedReply !== undefined &&
    box.thread.some(
      entry => entry.role === 'agent' && entry.callId === box.callId && entry.text === resolvedReply,
    );

  const handleRelease = (): void => {
    if (!hasActiveWait || activeWait === undefined || box.isSubmitting) {
      return;
    }
    const checked = validateWaitReleaseMessage(box.draft, maxMessageBytes);
    if (!checked.ok) {
      setProblem(checked.error);
      return;
    }
    setProblem(null);
    onSubmitRelease(activeWait.wait_id);
  };

  const handleSendMessage = (): void => {
    if (box.isSubmitting || !canMessage) {
      return;
    }
    const checked = validateWaitReleaseMessage(box.draft, maxMessageBytes);
    if (!checked.ok) {
      setProblem(checked.error);
      return;
    }
    if (checked.message === undefined) {
      return;
    }
    setProblem(null);
    onSubmitSteer();
  };

  const trimmedDraft = box.draft.trim();
  const submitLabel = hasActiveWait
    ? (trimmedDraft.length > 0 ? 'Send & stop wait' : 'Stop wait')
    : 'Send';
  const isSubmitDisabled =
    box.isSubmitting ||
    !canMessage ||
    (!hasActiveWait && trimmedDraft.length === 0);
  const errorText = problem ?? box.error;
  const messagePlaceholder = hasActiveWait
    ? 'Write a message to send when stopping this wait…'
    : canMessage
      ? 'Write a message to steer the agent…'
      : 'This wait has finished';

  return (
    <FloatingPanel
      side="end"
      layer="pane"
      label="Async messages"
      title="Async messages"
      subtitle={statusLabel === '' ? undefined : statusLabel}
      region={region}
      isEdgeFixed={isEdgeFixed}
      onClose={onClose}
      footer={
        <>
          <StackItem size="fill">
            <TextArea
              label="Message"
              isLabelHidden
              placeholder={messagePlaceholder}
              value={box.draft}
              rows={2}
              size="sm"
              isDisabled={box.isSubmitting || !canMessage}
              onChange={(value: string) => onChangeDraft(value)}
            />
          </StackItem>
          <Button
            label={submitLabel}
            variant="primary"
            size="sm"
            isLoading={box.isSubmitting}
            isDisabled={isSubmitDisabled}
            data-testid="wait-messages-submit"
            onClick={hasActiveWait ? handleRelease : handleSendMessage}
          />
        </>
      }
    >
      <VStack gap={2} width="100%" data-testid="wait-messages-thread">
        {box.thread.map(entry => (
          <Card
            key={entry.id}
            variant={entry.role === 'user' ? 'default' : 'muted'}
            padding={2}
            width="100%"
          >
            <VStack gap={0.5} width="100%">
              <Text type="supporting" color="secondary" weight="semibold">
                {entry.role === 'user' ? 'You' : 'Agent'}
              </Text>
              <MessageBody text={entry.text} />
            </VStack>
          </Card>
        ))}

        {resolvedReply !== undefined && !threadHasSelectedReply ? (
          <Card variant="muted" padding={2} width="100%">
            <VStack gap={0.5} width="100%">
              <Text type="supporting" color="secondary" weight="semibold">
                Agent
              </Text>
              <MessageBody text={resolvedReply} />
            </VStack>
          </Card>
        ) : null}

        <Text type="supporting" color="secondary">
          {guidanceText}
        </Text>
        {errorText !== null ? (
          <Text type="supporting" color="secondary">
            {errorText}
          </Text>
        ) : null}
      </VStack>
    </FloatingPanel>
  );
}
