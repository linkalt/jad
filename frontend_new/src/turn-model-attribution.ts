import {parseMessageSettings, parseMessageUI} from './message-annotations.ts';

/** The model a turn was recorded as using: the provider, the model ID and, when recorded, the reasoning effort. */
export interface TurnModelAttribution {
  readonly provider: string;
  readonly model: string;
  readonly effort?: string;
}

interface AttributableMessage {
  readonly id: string;
  readonly sender: string;
  readonly ui?: unknown;
  readonly settings?: unknown;
}

/** The recorded `prepared_primary` selection of a user row, or undefined for anything else. */
export function userTurnModelAttribution(message: AttributableMessage): TurnModelAttribution | undefined {
  if (message.sender !== 'user') {
    return undefined;
  }
  const settings = parseMessageSettings(message.settings, true);
  if (settings?.scope !== 'prepared_primary' || settings.provider === undefined || settings.model === undefined) {
    return undefined;
  }
  const effort = settings.reasoning?.effort;
  return {
    provider: settings.provider,
    model: settings.model,
    ...(effort === undefined ? {} : {effort}),
  };
}

function turnIdByUserRows(messages: readonly AttributableMessage[]): Map<string, TurnModelAttribution> {
  const byTurnId = new Map<string, TurnModelAttribution>();
  for (const message of messages) {
    const turnId = parseMessageUI(message.ui)?.turnId;
    if (turnId === undefined || byTurnId.has(turnId)) {
      continue;
    }
    const attribution = userTurnModelAttribution(message);
    if (attribution !== undefined) {
      byTurnId.set(turnId, attribution);
    }
  }
  return byTurnId;
}

/**
 * The recorded model of each assistant row, keyed by row ID.
 *
 * The selection lives on the user row that started a turn, never on the assistant rows, and never in the
 * pane's next-run choice. A row is matched through its `ui.turnId`; only a turn whose initiating user row
 * carries no turn ID at all (a run whose user row was saved before the turn ID existed) is matched by
 * position, and only until another turn's assistant row intervenes.
 */
export function resolveAssistantTurnModels(
  messages: readonly AttributableMessage[],
): ReadonlyMap<string, TurnModelAttribution> {
  const byTurnId = turnIdByUserRows(messages);
  const result = new Map<string, TurnModelAttribution>();
  // The enclosing initiating user row, usable for positional matching only while it has no turn ID. Its
  // assistant rows carry one turn ID at most; a row of another turn ends the match.
  let unkeyed: TurnModelAttribution | undefined;
  let unkeyedTurnId: string | undefined;
  for (const message of messages) {
    const ui = parseMessageUI(message.ui);
    if (message.sender === 'user') {
      if (ui?.kind !== 'steer' && ui?.kind !== 'stop_hook') {
        unkeyed = ui?.turnId === undefined ? userTurnModelAttribution(message) : undefined;
        unkeyedTurnId = undefined;
      }
      continue;
    }
    if (message.sender !== 'assistant') {
      continue;
    }
    const turnId = ui?.turnId;
    let fallback = unkeyed;
    if (turnId !== undefined && unkeyed !== undefined) {
      unkeyedTurnId ??= turnId;
      if (unkeyedTurnId !== turnId) {
        unkeyed = undefined;
        fallback = undefined;
      }
    }
    const attribution = turnId === undefined ? fallback : (byTurnId.get(turnId) ?? fallback);
    if (attribution !== undefined) {
      result.set(message.id, attribution);
    }
  }
  return result;
}

/** The recorded model of the live assistant row's turn; undefined when the turn ID is absent or unmatched. */
export function resolveLiveAssistantModel(
  messages: readonly AttributableMessage[],
  liveTurnId: string | undefined,
): TurnModelAttribution | undefined {
  if (liveTurnId === undefined || liveTurnId === '') {
    return undefined;
  }
  return turnIdByUserRows(messages).get(liveTurnId);
}
