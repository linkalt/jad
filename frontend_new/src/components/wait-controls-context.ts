import {createContext} from 'react';
import type {WaitControlsState} from '../api';

export interface WaitControlsContextValue {
  waitControls: WaitControlsState | undefined;
  onOpenWaitBox: (callId: string, selectedMessages?: string) => void;
}

/** Absent outside a conversation pane (for example, inside SubagentTranscript). */
export const WaitControlsContext = createContext<WaitControlsContextValue | null>(null);
