/**
 * How a tool group with several calls is laid out: the first call is the
 * header row and the expander lists only the calls after it, so no call is
 * shown twice. The group stays expanded while the activity panel shows one of
 * the listed calls, or while any listed call carries active wait controls or
 * messages, so controls are never hidden behind a collapsed toggle. The header
 * call is always on screen, so it holds nothing open.
 */
export type ToolGroupLayout<T extends {callId: string}> = {
  header: T;
  listed: T[];
  holdsOpenPanel: boolean;
  holdsWaitControl: boolean;
};

export function toolGroupLayout<T extends {callId: string}>(
  calls: readonly T[],
  openKey: string | undefined,
  waitControlCallIds?: ReadonlySet<string>,
): ToolGroupLayout<T> {
  const [header, ...listed] = calls;
  if (header === undefined) {
    throw new Error('a tool group needs at least one call');
  }
  const holdsOpenPanel =
    openKey !== undefined && listed.some(entry => openKey === `tool-${entry.callId}`);
  const holdsWaitControl =
    waitControlCallIds !== undefined &&
    waitControlCallIds.size > 0 &&
    listed.some(entry => waitControlCallIds.has(entry.callId));
  return {header, listed, holdsOpenPanel, holdsWaitControl};
}
