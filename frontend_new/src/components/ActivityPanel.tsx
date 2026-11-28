import {useEffect} from 'react';
import type {ResizableRegion} from '@astryxdesign/core/Resizable';
import {subagentSectionOf} from '../subagent-transcript';
import {type ActivityDetail} from './activity-panel';
import {FloatingPanel} from './FloatingPanel';
import {SubagentTranscript} from './SubagentTranscript';
import {HostedToolDetail, ReasoningDetail, ToolCallDetail} from './TranscriptParts';

/**
 * One reasoning or tool block of the transcript, in the pane's right-edge panel.
 * The body is the transcript's own rendering of the block, so the two cannot
 * drift; Escape closes it like the close button.
 */
export function ActivityPanel({
  detail,
  region,
  isEdgeFixed,
  onClose,
  sessionRef,
  profile,
}: {
  detail: ActivityDetail;
  region: ResizableRegion;
  isEdgeFixed?: boolean;
  onClose: () => void;
  /** The session on screen and its profile: a subagent transcript is read from there on demand. */
  sessionRef?: string;
  profile?: string;
}) {
  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented) {
        onClose();
      }
    };
    document.addEventListener('keydown', handleKeyDown);
    return () => document.removeEventListener('keydown', handleKeyDown);
  }, [onClose]);

  // A subagent call shows its section from the moment it starts, not only once its result
  // (and so its summary) exists.
  const subagent = detail.kind === 'tool' ? subagentSectionOf(detail.call, detail.result) : undefined;
  const title =
    detail.kind === 'reasoning'
      ? 'Reasoning'
      : detail.name;
  const subtitle =
    detail.kind === 'reasoning'
      ? detail.isStreaming
        ? 'In progress'
        : undefined
      : detail.target;
  return (
    <FloatingPanel
      side="end"
      layer="pane"
      label={detail.kind === 'reasoning' ? 'Reasoning' : 'Tool call'}
      title={title}
      subtitle={subtitle}
      region={region}
      isEdgeFixed={isEdgeFixed}
      onClose={onClose}
    >
      {detail.kind === 'reasoning' && <ReasoningDetail content={detail.content} steps={detail.steps} />}
      {detail.kind === 'tool' && (
        <ToolCallDetail call={detail.call} result={detail.result} source={detail.source}>
          {subagent !== undefined && (
            <SubagentTranscript
              key={detail.key}
              summary={subagent.summary}
              settled={subagent.settled}
              resultStatus={detail.result?.status}
              sessionRef={sessionRef}
              profile={profile}
              callId={detail.call.callId}
            />
          )}
        </ToolCallDetail>
      )}
      {detail.kind === 'hosted' && <HostedToolDetail part={detail.part} source={detail.source} />}
    </FloatingPanel>
  );
}
