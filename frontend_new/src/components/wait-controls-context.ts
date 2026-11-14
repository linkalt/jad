import {createContext} from 'react';
import type {WaitControlsState} from '../api';
import type {AsyncWaitReleaseRecord} from '../wait-controls';

export interface WaitControlsContextValue {
  waitControls: WaitControlsState | undefined;
  /**
   * Opens one async call's messages. `selectedMessages` is the wait's own
   * message; `release` is what the call's result recorded of the conversation
   * the user had with it, which a stored session no longer carries anywhere else.
   */
  onOpenWaitBox: (
    callId: string,
    selectedMessages?: string,
    release?: AsyncWaitReleaseRecord,
  ) => void;
}

/** Absent outside a conversation pane (for example, inside SubagentTranscript). */
export const WaitControlsContext = createContext<WaitControlsContextValue | null>(null);
