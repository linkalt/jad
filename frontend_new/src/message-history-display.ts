/**
 * @file message-history-display.ts
 * @input A message's optional historical `settings` / `ui` annotations (possibly untyped)
 * @output Display rows (label/value text) for the user-message details disclosure
 * @position Pure display helper; reads only the message's own history, never current selections
 *
 * Only validated scope, mode, explicit reasoning effort and a known origin kind are shown.
 * Identity/profile/path fields are never read, so they cannot be displayed (D12).
 */
import {parseMessageSettings, parseMessageUI} from './message-annotations.ts';

export const NOT_RECORDED = 'not recorded';

export interface HistoryDisplayRow {
  label: string;
  value: string;
}

const ORIGIN_LABELS: Record<string, string> = {
  user: 'User',
  plan_execute: 'Plan execution',
  steer: 'Steering',
  stop_hook: 'Stop hook',
};

export interface HistoryDisplay {
  /** "Requested settings", "Prepared primary settings" or "Settings: not recorded". */
  heading: string;
  rows: HistoryDisplayRow[];
}

export function historyDisplay(message: {readonly settings?: unknown; readonly ui?: unknown}): HistoryDisplay {
  const settings = parseMessageSettings(message.settings);
  const ui = parseMessageUI(message.ui);
  const rows: HistoryDisplayRow[] = [];
  let heading = `Settings: ${NOT_RECORDED}`;
  if (settings !== undefined) {
    heading = settings.scope === 'requested' ? 'Requested settings' : 'Prepared primary settings';
    rows.push({label: 'Mode', value: settings.mode ?? NOT_RECORDED});
    rows.push({label: 'Reasoning effort', value: settings.reasoning?.effort ?? NOT_RECORDED});
  }
  rows.push({label: 'Origin', value: ui?.kind === undefined ? NOT_RECORDED : ORIGIN_LABELS[ui.kind]});
  return {heading, rows};
}
