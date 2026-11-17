import {Collapsible, Text, VStack} from '@astryxdesign/core';
import {historyDisplay} from '../message-history-display.ts';

/**
 * Collapsed disclosure of a user message's recorded settings and origin.
 * Shows only what the message itself recorded; absent facts read "not recorded".
 * Clicks stop here so using it never selects the row for front compaction.
 */
export function MessageHistoryDetails({message, defaultIsOpen = false}: {
  message: {readonly settings?: unknown; readonly ui?: unknown};
  defaultIsOpen?: boolean;
}) {
  const {heading, rows} = historyDisplay(message);
  return (
    <VStack gap={0.5} onClick={event => event.stopPropagation()}>
      <Collapsible trigger="Details" defaultIsOpen={defaultIsOpen}>
        <VStack gap={0.5}>
          <Text type="inherit" color="inherit">{heading}</Text>
          {rows.map(row => (
            <Text key={row.label} type="inherit" color="inherit">{`${row.label}: ${row.value}`}</Text>
          ))}
        </VStack>
      </Collapsible>
    </VStack>
  );
}
