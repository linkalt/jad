import {Avatar, Text, Tooltip, VStack} from '@astryxdesign/core';
import {historyDisplay} from '../message-history-display.ts';

/**
 * The user's avatar; hovering or focusing it shows the message's recorded Mode, Reasoning effort, Origin,
 * Provider and Model. Absent facts read "not recorded". Click and key events stop here so using the
 * tooltip never selects the row for front compaction.
 */
export function UserMessageAvatar({message}: {message: {readonly settings?: unknown; readonly ui?: unknown}}) {
  const {rows} = historyDisplay(message);
  return (
    <Tooltip
      placement="below"
      alignment="end"
      content={
        <VStack gap={0.5}>
          {rows.map(row => (
            <Text key={row.label} type="inherit" color="inherit">{`${row.label}: ${row.value}`}</Text>
          ))}
        </VStack>
      }
    >
      <span
        tabIndex={0}
        style={{display: 'inline-flex'}}
        onClick={event => event.stopPropagation()}
        onKeyDown={event => event.stopPropagation()}
      >
        <Avatar name="You" size="sm" tooltip={false} />
      </span>
    </Tooltip>
  );
}
