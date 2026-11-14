/**
 * @file WaitMessagesDrawer.tsx
 * @input Active wait control metadata, pane-local thread/draft state, and release callbacks
 * @output Non-modal pane-scoped Messages Box rendered above that pane's composer
 * @position Conversation UI for replying to an actively waiting `async(action: "wait")`
 *
 * Follows the same non-modal, pane-scoped pattern as `DraftRequestDrawer`: opening or
 * typing in this box never blocks other panes or the main composer, and closing it
 * ("Keep waiting") makes no backend request.
 */
import {useEffect, useState} from 'react';

import {
  Button,
  Card,
  HStack,
  Icon,
  IconButton,
  StackItem,
  Text,
  TextArea,
  VStack,
} from '@astryxdesign/core';
import {ChatComposerDrawer} from '@astryxdesign/core/Chat';
import * as stylex from '@stylexjs/stylex';

import type {WaitControlActive} from '../api';
import {
  formatWaitCountdown,
  validateWaitReleaseMessage,
  type WaitBoxViewState,
} from '../wait-controls';

const styles = stylex.create({
  scrollBody: {
    maxHeight: '45dvh',
  },
});

export interface WaitMessagesDrawerProps {
  box: WaitBoxViewState;
  activeWait: WaitControlActive | undefined;
  /** Displayed messages for the selected async call (live or finalized). */
  callMessages?: string;
  maxMessageBytes: number;
  deadlineTickMs: number;
  onChangeDraft: (value: string) => void;
  onSubmitRelease: (waitId: string) => void;
  onClose: () => void;
}

export function WaitMessagesDrawer({
  box,
  activeWait,
  callMessages,
  maxMessageBytes,
  deadlineTickMs,
  onChangeDraft,
  onSubmitRelease,
  onClose,
}: WaitMessagesDrawerProps) {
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

  const countdown = canStop && deadlineAt !== undefined
    ? formatWaitCountdown(deadlineAt, now)
    : '';

  const resolvedReply = callMessages?.trim() || box.selectedMessages?.trim() || undefined;
  const threadHasSelectedReply =
    resolvedReply !== undefined &&
    box.thread.some(
      entry => entry.role === 'agent' && entry.callId === box.callId && entry.text === resolvedReply,
    );

  const handleRelease = (): void => {
    if (!canStop || activeWait === undefined || box.isSubmitting) {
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

  const trimmedDraft = box.draft.trim();
  const submitLabel = trimmedDraft.length > 0 ? 'Send & stop wait' : 'Stop wait';
  const errorText = problem ?? box.error;

  return (
    <ChatComposerDrawer data-testid="wait-messages-drawer">
      <VStack gap={2} width="100%" isScrollable xstyle={styles.scrollBody}>
        <HStack align="center" justify="between" gap={2} width="100%">
          <HStack align="center" gap={2}>
            <Text type="label">Messages</Text>
            {canStop && countdown !== '' ? (
              <Text type="supporting" color="secondary" hasTabularNumbers>
                {countdown}
              </Text>
            ) : !canStop ? (
              <Text type="supporting" color="secondary">
                Wait finished
              </Text>
            ) : null}
          </HStack>
          <IconButton
            label={canStop ? 'Keep waiting' : 'Close'}
            tooltip={canStop ? 'Keep waiting and close' : 'Close messages'}
            icon={<Icon icon="close" size="sm" />}
            variant="ghost"
            size="sm"
            onClick={onClose}
          />
        </HStack>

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
              <Text type="body">{entry.text}</Text>
            </VStack>
          </Card>
        ))}

        {resolvedReply !== undefined && !threadHasSelectedReply ? (
          <Card variant="muted" padding={2} width="100%">
            <VStack gap={0.5} width="100%">
              <Text type="supporting" color="secondary" weight="semibold">
                Agent
              </Text>
              <Text type="body">{resolvedReply}</Text>
            </VStack>
          </Card>
        ) : null}

        {canStop && activeWait !== undefined ? (
          <>
            <Text type="supporting" color="secondary">
              Stopping this wait lets the agent respond now. Background handles will keep running.
            </Text>
            <TextArea
              label="Message (optional)"
              placeholder="Write a message to send when stopping this wait…"
              value={box.draft}
              rows={2}
              size="sm"
              isDisabled={box.isSubmitting}
              onChange={(value: string) => onChangeDraft(value)}
            />
            {errorText !== null ? (
              <Text type="supporting" color="secondary">
                {errorText}
              </Text>
            ) : null}
            <HStack align="center" gap={2}>
              <StackItem size="static">
                <Button
                  label={submitLabel}
                  variant="primary"
                  size="sm"
                  isLoading={box.isSubmitting}
                  isDisabled={box.isSubmitting}
                  onClick={handleRelease}
                />
              </StackItem>
              <StackItem size="static">
                <Button
                  label="Keep waiting"
                  variant="ghost"
                  size="sm"
                  isDisabled={box.isSubmitting}
                  onClick={onClose}
                />
              </StackItem>
            </HStack>
          </>
        ) : (
          <>
            <Text type="supporting" color="secondary">
              This wait has finished. You can no longer stop it or send a wait message.
            </Text>
            {box.draft.length > 0 ? (
              <TextArea
                label="Unsent message"
                value={box.draft}
                rows={2}
                size="sm"
                isReadOnly
                onChange={() => {}}
              />
            ) : null}
            {errorText !== null ? (
              <Text type="supporting" color="secondary">
                {errorText}
              </Text>
            ) : null}
            <HStack align="center" gap={2}>
              <StackItem size="static">
                <Button
                  label="Close"
                  variant="secondary"
                  size="sm"
                  onClick={onClose}
                />
              </StackItem>
            </HStack>
          </>
        )}
      </VStack>
    </ChatComposerDrawer>
  );
}
