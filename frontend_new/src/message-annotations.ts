/**
 * @file message-annotations.ts
 * @input Raw projected `ui`, `settings`, `responseIds` fields on WebUI messages and SSE run-input/steer payloads
 * @output Typed, allowlisted, non-authoritative message annotations and sanitized input/steer notification events
 * @position Transport-layer runtime sanitation and protocol validation for Steps 9-12 backend contracts
 *
 * All metadata (`ui`, `settings`) is optional and non-authoritative: malformed or unknown
 * values are omitted independently without rejecting messages, fabricating defaults, or
 * leaking private local provenance (`model_ref`, `profile`, `model_path`, etc.).
 * `responseIds` is separate metadata-independent complete render provenance: only a
 * nonempty list of distinct nonempty strings is admitted (all-or-nothing).
 */

export const CLIENT_MESSAGE_ID_MAX_BYTES = 128;

export type WebUiMessageUIKind = 'user' | 'plan_execute' | 'steer' | 'stop_hook';

export interface WebUiMessageUI {
  turnId?: string;
  clientMessageId?: string;
  kind?: WebUiMessageUIKind;
}

export type WebUiMessageSettingsScope = 'requested' | 'prepared_primary';
export type WebUiMessageSettingsMode = 'normal' | 'plan';

export interface WebUiMessageSettingsReasoning {
  effort: string;
}

export interface WebUiMessageSettings {
  version: 1;
  scope: WebUiMessageSettingsScope;
  /** Admitted primary selection; present only together with `model`, only under `prepared_primary`. */
  provider?: string;
  model?: string;
  reasoning?: WebUiMessageSettingsReasoning;
  mode?: WebUiMessageSettingsMode;
}

/**
 * Accepted initiating input SSE payload (`event: input`).
 * Optional fields may be omitted when unknown or malformed on the wire.
 */
export interface RunInputAcceptedEvent {
  turn_id: string;
  has_message?: boolean;
  message_id?: string;
  client_message_id?: string;
  /** Admitted primary provider/model of the accepted visible user row; absent unless the marker proves it. */
  settings?: WebUiMessageSettings;
}

/**
 * Compact marker describing the latest stored steering append (`last` in `steer_state`).
 * Missing/malformed fields are omitted rather than defaulted.
 */
export interface SteerAppendMarker {
  has_message?: boolean;
  message_id?: string;
  client_message_id?: string;
  sequence?: number;
}

/**
 * Steering stored SSE payload (`event: steer`).
 * Legacy servers emit `turn_id` and `items` without newer correlation fields.
 */
export interface RunSteerEvent {
  turn_id: string;
  items?: unknown[];
  has_message?: boolean;
  message_id?: string;
  client_message_id?: string;
  sequence?: number;
  persisted_through?: number;
}

/**
 * Compact steering watermark/replay SSE payload (`event: steer_state`).
 */
export interface RunSteerStateEvent {
  turn_id: string;
  persisted_through?: number;
  closed?: boolean;
  last?: SteerAppendMarker;
}

/**
 * Positional descriptor for one dropped steering entry in `steer_dropped.messages`.
 * Missing/malformed fields remain absent so missing `write_failed` is never read as false.
 */
export interface DroppedSteerDescriptor {
  client_message_id?: string;
  sequence?: number;
  write_failed?: boolean;
}

/**
 * Dropped steering notification SSE payload (`event: steer_dropped`).
 */
export interface RunSteerDroppedEvent {
  turn_id: string;
  inputs?: unknown[];
  messages?: DroppedSteerDescriptor[];
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function nonemptyString(value: unknown): string | undefined {
  return typeof value === 'string' && value.length > 0 ? value : undefined;
}

export function isNonnegativeSafeInteger(value: unknown): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0;
}

export function parseNonnegativeSafeInteger(value: unknown): number | undefined {
  if (!isNonnegativeSafeInteger(value)) {
    return undefined;
  }
  return value === 0 ? 0 : value;
}

/**
 * Positive safe integer queue sequence (`1..Number.MAX_SAFE_INTEGER`).
 * Zero, negative, fractional, string, and unsafe numbers return `undefined`.
 */
export function parseSteerSequence(value: unknown): number | undefined {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value <= 0) {
    return undefined;
  }
  return value;
}

/**
 * Validates a client correlation token against the backend protocol:
 * 1 to 128 printable ASCII characters/bytes (`0x20`..`0x7e`), without trimming or rewriting.
 */
export function isValidClientMessageId(value: unknown): value is string {
  if (typeof value !== 'string' || value.length === 0 || value.length > CLIENT_MESSAGE_ID_MAX_BYTES) {
    return false;
  }
  for (let index = 0; index < value.length; index += 1) {
    const code = value.charCodeAt(index);
    if (code < 0x20 || code > 0x7e) {
      return false;
    }
  }
  return true;
}

function isMessageUIKind(value: unknown): value is WebUiMessageUIKind {
  return value === 'user' || value === 'plan_execute' || value === 'steer' || value === 'stop_hook';
}

function isMessageSettingsScope(value: unknown): value is WebUiMessageSettingsScope {
  return value === 'requested' || value === 'prepared_primary';
}

function isMessageSettingsMode(value: unknown): value is WebUiMessageSettingsMode {
  return value === 'normal' || value === 'plan';
}

/**
 * Sanitizes projected `ui` hints on a message without requiring a version field.
 * Invalid individual fields are omitted; an empty result becomes `undefined`.
 */
export function parseMessageUI(value: unknown): WebUiMessageUI | undefined {
  if (!isRecord(value)) {
    return undefined;
  }
  const turnId = nonemptyString(value.turnId);
  const clientMessageId = isValidClientMessageId(value.clientMessageId)
    ? value.clientMessageId
    : undefined;
  const kind = isMessageUIKind(value.kind) ? value.kind : undefined;
  if (turnId === undefined && clientMessageId === undefined && kind === undefined) {
    return undefined;
  }
  return {
    ...(turnId === undefined ? {} : {turnId}),
    ...(clientMessageId === undefined ? {} : {clientMessageId}),
    ...(kind === undefined ? {} : {kind}),
  };
}

const PROVIDER_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const MODEL_CHARS_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._+:/-]{0,255}$/;
const EFFORT_PATTERN = /^[A-Za-z0-9._-]{1,64}$/;
const MODEL_URI_PREFIX_PATTERN = /^(?:file|https?):/i;

function isWireProvider(value: unknown): value is string {
  return typeof value === 'string' && PROVIDER_PATTERN.test(value);
}

/** Mirrors the Go codec's `validMetaModel`: namespaced IDs and tags pass; paths, drive paths and URIs do not. */
function isWireModel(value: unknown): value is string {
  if (typeof value !== 'string' || !MODEL_CHARS_PATTERN.test(value)) {
    return false;
  }
  if (value.includes(':/') || MODEL_URI_PREFIX_PATTERN.test(value)) {
    return false;
  }
  return value.split('/').every(segment => segment !== '' && segment !== '.' && segment !== '..');
}

/**
 * Sanitizes projected `settings` (`version: 1`, `scope: 'requested' | 'prepared_primary'`)
 * and explicitly constructs allowlisted fields so unknown/private fields are never retained.
 * With `allowPrimary`, a complete valid provider/model pair under `prepared_primary` is also kept,
 * and then the effort must be a wire-safe token; a partial or invalid pair is dropped as a pair only.
 */
export function parseMessageSettings(
  value: unknown,
  allowPrimary = false,
): WebUiMessageSettings | undefined {
  if (!isRecord(value) || value.version !== 1 || !isMessageSettingsScope(value.scope)) {
    return undefined;
  }
  const mode = isMessageSettingsMode(value.mode) ? value.mode : undefined;
  let effort = isRecord(value.reasoning) ? nonemptyString(value.reasoning.effort) : undefined;
  let pair: {provider: string; model: string} | undefined;
  if (
    allowPrimary &&
    value.scope === 'prepared_primary' &&
    isWireProvider(value.provider) &&
    isWireModel(value.model)
  ) {
    pair = {provider: value.provider, model: value.model};
    if (effort !== undefined && !EFFORT_PATTERN.test(effort)) {
      effort = undefined;
    }
  }
  return {
    version: 1,
    scope: value.scope,
    ...(pair === undefined ? {} : pair),
    ...(effort === undefined ? {} : {reasoning: {effort}}),
    ...(mode === undefined ? {} : {mode}),
  };
}

/**
 * Validates metadata-free authoritative `responseIds` provenance all-or-nothing:
 * only a nonempty array of distinct nonempty strings is retained, preserving order.
 */
export function parseMessageResponseIds(value: unknown): string[] | undefined {
  if (!Array.isArray(value) || value.length === 0) {
    return undefined;
  }
  const seen = new Set<string>();
  const out: string[] = [];
  for (const entry of value) {
    const id = nonemptyString(entry);
    if (id === undefined || seen.has(id)) {
      return undefined;
    }
    seen.add(id);
    out.push(id);
  }
  return out;
}

const DELIVERED_AT_PATTERN = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d{1,9})?Z$/;

/**
 * The server's explicit whole-turn delivery time: UTC RFC 3339, seconds with an optional fraction of up
 * to nanoseconds (Go's RFC3339Nano output), real calendar values. Anything else is absent; the original
 * string is returned unchanged so no precision is lost.
 */
export function parseDeliveredAt(value: unknown): string | undefined {
  if (typeof value !== 'string') {
    return undefined;
  }
  const match = DELIVERED_AT_PATTERN.exec(value);
  if (match === null) {
    return undefined;
  }
  const [year, month, day, hour, minute, second] = match.slice(1, 7).map(Number) as [
    number, number, number, number, number, number,
  ];
  if (hour > 23 || minute > 59 || second > 59) {
    return undefined;
  }
  const date = new Date(Date.UTC(year, month - 1, day));
  if (date.getUTCFullYear() !== year || date.getUTCMonth() !== month - 1 || date.getUTCDate() !== day) {
    return undefined;
  }
  return value;
}

/**
 * The delivery time as the viewer's local hour and minute, the style of the row's own time. Undefined
 * when the value is not a valid delivery time, so no clock is ever invented.
 */
export function formatDeliveredTime(deliveredAt: unknown): string | undefined {
  const valid = parseDeliveredAt(deliveredAt);
  if (valid === undefined) {
    return undefined;
  }
  // Only the minute is shown, so the fraction is dropped before the platform parser sees it.
  const ms = Date.parse(valid.replace(/\.\d+Z$/, 'Z'));
  return Number.isNaN(ms)
    ? undefined
    : new Date(ms).toLocaleTimeString([], {hour: 'numeric', minute: '2-digit'});
}

/**
 * `full` (a whole-message fetch) with the delivery fact of `current`, the published canonical row of the
 * same id: a fetch only enriches content, so an earlier fetch cannot erase the row's proof and a stale one
 * cannot stamp a row the snapshot did not.
 */
export function withCurrentDelivery<T extends {deliveredAt?: string}>(
  full: T,
  current: {deliveredAt?: string},
): T {
  if (full.deliveredAt === current.deliveredAt) {
    return full;
  }
  const {deliveredAt: _stale, ...rest} = full;
  return (current.deliveredAt === undefined ? rest : {...rest, deliveredAt: current.deliveredAt}) as T;
}

/**
 * Returns a shallow copy of `message` with sanitized optional `ui`, `settings`, `responseIds` and
 * `deliveredAt` fields without mutating the caller's object or turning bad annotations
 * into message-level errors.
 */
export function sanitizeMessageAnnotations<T extends object>(message: T): T {
  const record = message as Record<string, unknown>;
  const ui = parseMessageUI(record.ui);
  const settings = parseMessageSettings(record.settings, record.sender === 'user');
  const responseIds = parseMessageResponseIds(record.responseIds);
  // Only a finished assistant message can carry the whole-turn proof; anywhere else the claim is absent.
  const deliveredAt =
    record.sender === 'assistant' && record.status !== 'streaming'
      ? parseDeliveredAt(record.deliveredAt)
      : undefined;
  const next: Record<string, unknown> = {...record};
  delete next.ui;
  delete next.settings;
  delete next.responseIds;
  delete next.deliveredAt;
  if (ui !== undefined) {
    next.ui = ui;
  }
  if (settings !== undefined) {
    next.settings = settings;
  }
  if (responseIds !== undefined) {
    next.responseIds = responseIds;
  }
  if (deliveredAt !== undefined) {
    next.deliveredAt = deliveredAt;
  }
  return next as T;
}

function extractMessageIdentity(raw: Record<string, unknown>): {
  has_message?: boolean;
  message_id?: string;
} {
  if (typeof raw.has_message !== 'boolean') {
    return {};
  }
  if (!raw.has_message) {
    return {has_message: false};
  }
  const messageId = nonemptyString(raw.message_id);
  return messageId === undefined
    ? {has_message: true}
    : {has_message: true, message_id: messageId};
}

export function parseRunInputAcceptedEvent(value: unknown): RunInputAcceptedEvent | undefined {
  if (!isRecord(value)) {
    return undefined;
  }
  const turnId = nonemptyString(value.turn_id);
  if (turnId === undefined) {
    return undefined;
  }
  const identity = extractMessageIdentity(value);
  const settings =
    identity.has_message === true && identity.message_id !== undefined
      ? parseMessageSettings(value.settings, true)
      : undefined;
  return {
    turn_id: turnId,
    ...identity,
    ...(isValidClientMessageId(value.client_message_id)
      ? {client_message_id: value.client_message_id}
      : {}),
    ...(settings?.provider === undefined ? {} : {settings}),
  };
}

export function parseSteerAppendMarker(value: unknown): SteerAppendMarker | undefined {
  if (!isRecord(value)) {
    return undefined;
  }
  const identity = extractMessageIdentity(value);
  const clientMessageId = isValidClientMessageId(value.client_message_id)
    ? value.client_message_id
    : undefined;
  const sequence = parseSteerSequence(value.sequence);
  if (
    identity.has_message === undefined &&
    identity.message_id === undefined &&
    clientMessageId === undefined &&
    sequence === undefined
  ) {
    return undefined;
  }
  return {
    ...identity,
    ...(clientMessageId === undefined ? {} : {client_message_id: clientMessageId}),
    ...(sequence === undefined ? {} : {sequence}),
  };
}

export function parseRunSteerEvent(value: unknown): RunSteerEvent | undefined {
  if (!isRecord(value)) {
    return undefined;
  }
  const turnId = nonemptyString(value.turn_id);
  if (turnId === undefined) {
    return undefined;
  }
  const sequence = parseSteerSequence(value.sequence);
  const persistedThrough = parseNonnegativeSafeInteger(value.persisted_through);
  return {
    turn_id: turnId,
    ...(Array.isArray(value.items) ? {items: [...value.items]} : {}),
    ...extractMessageIdentity(value),
    ...(isValidClientMessageId(value.client_message_id)
      ? {client_message_id: value.client_message_id}
      : {}),
    ...(sequence === undefined ? {} : {sequence}),
    ...(persistedThrough === undefined ? {} : {persisted_through: persistedThrough}),
  };
}

export function parseRunSteerStateEvent(value: unknown): RunSteerStateEvent | undefined {
  if (!isRecord(value)) {
    return undefined;
  }
  const turnId = nonemptyString(value.turn_id);
  if (turnId === undefined) {
    return undefined;
  }
  const persistedThrough = parseNonnegativeSafeInteger(value.persisted_through);
  const last = parseSteerAppendMarker(value.last);
  return {
    turn_id: turnId,
    ...(persistedThrough === undefined ? {} : {persisted_through: persistedThrough}),
    ...(typeof value.closed === 'boolean' ? {closed: value.closed} : {}),
    ...(last === undefined ? {} : {last}),
  };
}

function parseDroppedSteerDescriptor(value: unknown): DroppedSteerDescriptor {
  if (!isRecord(value)) {
    return {};
  }
  const sequence = parseSteerSequence(value.sequence);
  return {
    ...(isValidClientMessageId(value.client_message_id)
      ? {client_message_id: value.client_message_id}
      : {}),
    ...(sequence === undefined ? {} : {sequence}),
    ...(typeof value.write_failed === 'boolean' ? {write_failed: value.write_failed} : {}),
  };
}

export function parseRunSteerDroppedEvent(value: unknown): RunSteerDroppedEvent | undefined {
  if (!isRecord(value)) {
    return undefined;
  }
  const turnId = nonemptyString(value.turn_id);
  if (turnId === undefined) {
    return undefined;
  }
  return {
    turn_id: turnId,
    ...(Array.isArray(value.inputs) ? {inputs: [...value.inputs]} : {}),
    ...(Array.isArray(value.messages)
      ? {messages: value.messages.map(parseDroppedSteerDescriptor)}
      : {}),
  };
}
