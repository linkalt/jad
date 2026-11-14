/**
 * The panels that belong to one conversation rather than to the app.
 *
 * The run inspector, the prompt library and an async wait's messages all read
 * one view's run, so each pane owns them: opening one in a pane leaves the
 * others untouched. `wait` is the exception in how it opens — not from a
 * composer toggle but from the stop icon of the async call in the transcript,
 * which wants that wait's conversation on the edge rather than its tool result
 * (that one is `activity`). The activity panels (notifications, checkpoints)
 * are the app's own, and they show in the left window — see `left-panel.ts`.
 */
export type ConversationPanelId = 'inspector' | 'prompts' | 'resources' | 'activity' | 'wait';

/**
 * A pane's own right-edge toggle: it closes the panel it already shows, and any
 * other toggle hands the pane's edge over.
 */
export function conversationPanelAfterToggle(
  current: ConversationPanelId | null,
  target: ConversationPanelId,
): ConversationPanelId | null {
  return current === target ? null : target;
}

/**
 * A reasoning or tool block of the transcript opens the pane's right-edge panel
 * (`activity`). Clicking the block that is already open closes the panel; any
 * other block takes it over.
 */
export function activityClickOutcome(
  current: ConversationPanelId | null,
  openKey: string | undefined,
  key: string,
): 'open' | 'close' {
  return current === 'activity' && openKey === key ? 'close' : 'open';
}

/** Whether a block's source values differ from the ones the open panel last got. */
export function activityRefsChanged(previous: readonly unknown[] | undefined, next: readonly unknown[]): boolean {
  return (
    previous === undefined ||
    previous.length !== next.length ||
    next.some((value, index) => !Object.is(value, previous[index]))
  );
}
