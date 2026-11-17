export interface TranscriptLoadPolicy {
  sessionId: string;
  activeRunSessionId: string | null;
  attachedRunSessionId: string | null;
  transcriptHydrated: boolean;
}

/**
 * A client-started run owns its optimistic turn in memory until Step 16 adds
 * pending-input merge protection, so polling skips transcript snapshots for
 * client-owned active runs. An attached view has no local optimistic input in
 * this client and must continue configured snapshots even after hydration.
 */
export function shouldSkipTranscriptLoad({
  sessionId,
  activeRunSessionId,
  attachedRunSessionId,
}: TranscriptLoadPolicy): boolean {
  if (activeRunSessionId !== sessionId) {
    return false;
  }

  return attachedRunSessionId !== sessionId;
}
