/**
 * @file message-history-display.ts
 * @input A message's optional historical `settings` / `ui` annotations (possibly untyped)
 * @output Display rows (label/value text) for the user-bubble avatar tooltip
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
  const settings = parseMessageSettings(message.settings, true);
  const ui = parseMessageUI(message.ui);
  let heading = `Settings: ${NOT_RECORDED}`;
  if (settings !== undefined) {
    heading = settings.scope === 'requested' ? 'Requested settings' : 'Prepared primary settings';
  }
  // Provider/model are only ever the server's validated prepared_primary pair (parseMessageSettings drops
  // them for any other scope or an invalid token), so a requested or half-recorded pair reads "not recorded".
  const primary = settings?.scope === 'prepared_primary' && settings.provider !== undefined && settings.model !== undefined;
  const rows: HistoryDisplayRow[] = [
    {label: 'Mode', value: settings?.mode ?? NOT_RECORDED},
    {label: 'Reasoning effort', value: settings?.reasoning?.effort ?? NOT_RECORDED},
    {label: 'Origin', value: ui?.kind === undefined ? NOT_RECORDED : ORIGIN_LABELS[ui.kind]},
    {label: 'Provider', value: primary ? settings.provider! : NOT_RECORDED},
    {label: 'Model', value: primary ? settings.model! : NOT_RECORDED},
  ];
  return {heading, rows};
}
