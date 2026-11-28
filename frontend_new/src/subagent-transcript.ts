/**
 * @file subagent-transcript.ts
 * @input A subagent transcript (the steps fetched on demand by the subagent route; the
 *   tool result itself carries only a summary)
 * @output The steps worth showing below the result, and the read-only message they make
 * @position Used by components/SubagentTranscript.tsx
 *
 * The snapshot is one-shot and non-streaming. Completed steps render; while the child is
 * `running` the snapshot's `running` step (the finished parts of the response it is on, never
 * a token stream) renders too, so a part shows when it has finished. Pending or unknown steps
 * are dropped, as are steps with nothing to show, and a `running` step is dropped from a
 * snapshot that does not say the child runs. A snapshot that fails validation shows nothing.
 *
 * The child's last text is the content of a result that came back with it whole, so a
 * successful result's transcript shows the word `done` in its place (see
 * `subagentTranscriptMessages`); a result that does not hold it whole (`omitsLastText` on its
 * summary: handed off, cut, failed, lost), whose status is not success, or whose snapshot says
 * its last step may not be the child's newest response (`mayHaveNewer`), keeps the text. The
 * snapshot and the shared renderer stay whole. The panel keeps the newest steps only (the
 * `maxSteps` window, head-truncated) and says so above the first step when it, or the server
 * (`earlierOmitted`), left earlier steps out (`subagentEarlierOmittedNote`).
 */
import {
  validSubagentTranscript,
  type WebUiMessageStep,
  type WebUiPart,
  type WebUiSubagentStep,
  type WebUiSubagentSummary,
  type WebUiSubagentTranscript,
  type WebUiToolResultPart,
} from './api.ts';
import type {ReadOnlyMessage} from './read-only-transcript.ts';

/** The completed steps of a subagent snapshot, in order; empty when absent. */
export function completedSubagentSteps(
  subagent: WebUiSubagentTranscript | undefined,
): WebUiSubagentStep[] {
  // A malformed snapshot is ignored whole, the way the stream drops it from the result.
  const valid = validSubagentTranscript(subagent);
  if (!valid) return [];
  return valid.steps.filter(step => step.status === 'completed' && step.parts.length > 0);
}

/**
 * The steps a snapshot shows: its completed steps and, only while it says the child is
 * running, the `running` step (the finished parts of the response the child is on). A
 * snapshot that does not say it runs ignores a `running` step, as it always has.
 */
function visibleSubagentSteps(subagent: WebUiSubagentTranscript | undefined): WebUiSubagentStep[] {
  const valid = validSubagentTranscript(subagent);
  if (!valid) return [];
  const live = valid.running === true;
  return valid.steps.filter(
    step => step.parts.length > 0 && (step.status === 'completed' || (live && step.status === 'running')),
  );
}

/** How many steps of the snapshot are completed; a `running` step is not one yet. */
function completedStepCount(subagent: WebUiSubagentTranscript): number {
  return subagent.steps.filter(step => step.status === 'completed').length;
}

const isToolCall = (part: WebUiPart) => part.type === 'tool_call' || part.type === 'hosted_tool';

/** What the tool result says of the child's last text; see `WebUiSubagentSummary`. */
export interface SubagentResultShape {
  omitsLastText?: boolean;
  /** The parent's call has no result yet, so no copy of the child's last text exists above to leave out. */
  unsettled?: boolean;
  /**
   * The tool result's status. The final summary becomes `done` only for `success`; any other
   * status (or none) leaves the transcript whole.
   */
  status?: WebUiToolResultPart['status'];
}

/** Whether the snapshot says its last step may not be the newest response; read as `validSubagentTranscript` does. */
function mayHaveNewer(subagent: WebUiSubagentTranscript | undefined): boolean {
  return subagent?.mayHaveNewer !== undefined && subagent.mayHaveNewer !== false;
}

/** The note above a transcript that shows only the child's newest steps. */
export const SUBAGENT_EARLIER_OMITTED_NOTE = 'Earlier steps are not shown.';

/**
 * The line that says the transcript starts after the child's first step. The server keeps
 * the newest steps whole and drops the oldest, so the note goes above the first step. A
 * transcript with nothing to show can carry it too (the server read only the middle of one
 * very long line): the note then stands beside "No steps to show.".
 */
export function subagentEarlierOmittedNote(subagent: WebUiSubagentTranscript | undefined): string | undefined {
  const valid = validSubagentTranscript(subagent);
  return valid?.earlierOmitted === true ? SUBAGENT_EARLIER_OMITTED_NOTE : undefined;
}

/**
 * The line that ends a running child's transcript. The step number is the count of steps
 * completed plus one (the step the child works on is not counted), which is the child's own
 * number only when no earlier step was left out.
 */
export function subagentWorkingNote(subagent: WebUiSubagentTranscript): string {
  return subagent.earlierOmitted === true ? 'Working on the next step…' : `Working on step ${completedStepCount(subagent) + 1}…`;
}

/**
 * The steps to show: the completed steps (and the `running` step while the child runs), with
 * the child's last text replaced by the word `done` when the result above already shows it.
 * That is the case only for a successful result (`status` is `success`) that holds the text
 * whole, so a failed or timed-out result (its status is `error`) keeps the transcript whole.
 * A result that omits the text (`omitsLastText`) gets its snapshot shown whole: it holds a run
 * id (the child is still going, or ended after the result was served), only the head of the
 * text (cut), no text (failed), or text that can be a step the snapshot leaves out (lost). A
 * snapshot that says its last step may not be the child's newest response (`mayHaveNewer`: it
 * stopped at a limit, refused or withheld a later response) is shown whole as well, since the
 * result's text may belong to a step the snapshot does not show; that text can then appear
 * twice, which is the cheaper mistake. Nothing is left out or replaced while the parent's call
 * is unsettled (no result holds the text yet) or the child is still running (`running`: its
 * last step is not its end): the replacement applies only to a settled, successful result, an
 * uncut text and a finished child.
 */
function shownSubagentSteps(
  subagent: WebUiSubagentTranscript | undefined,
  result: SubagentResultShape,
): WebUiSubagentStep[] {
  const steps = visibleSubagentSteps(subagent);
  if (
    steps.length === 0 ||
    result.unsettled === true ||
    subagent?.running === true ||
    result.omitsLastText === true ||
    mayHaveNewer(subagent) ||
    result.status !== 'success'
  ) {
    return steps;
  }
  return withDoneForFinalSummary(steps);
}

/** The word a successful child's transcript ends with where its final summary would repeat the tool result. */
export const SUBAGENT_DONE_TEXT = 'done';

/**
 * A successful finished child ends with a summary, which the tool result above holds whole;
 * the transcript says `done` in its place (at the first text of the last step, whatever else
 * that step holds), instead of showing the same text twice. A last step with no text is left
 * as it is, and so is a summary that carries images or files: those are the child's content,
 * which the word would hide. The caller holds the conditions under which the result holds the
 * text (see `shownSubagentSteps`).
 */
function withDoneForFinalSummary(steps: WebUiSubagentStep[]): WebUiSubagentStep[] {
  const last = steps[steps.length - 1];
  const texts = last.parts.filter((part): part is Extract<WebUiPart, {type: 'text'}> => part.type === 'text');
  if (texts.length === 0 || texts.some(part => (part.images?.length ?? 0) > 0 || (part.files?.length ?? 0) > 0)) return steps;
  const parts: WebUiPart[] = [];
  for (const part of last.parts) {
    if (part.type !== 'text') parts.push(part);
    else if (part === texts[0]) parts.push({type: 'text', text: SUBAGENT_DONE_TEXT});
  }
  return [...steps.slice(0, -1), {...last, parts}];
}

/** What the open panel shows of a snapshot: the read-only messages and the head-omission note. */
export interface SubagentTranscriptView {
  messages: ReadOnlyMessage[];
  /** `SUBAGENT_EARLIER_OMITTED_NOTE` when the server or the `maxSteps` window left earlier steps out. */
  earlierNote: string | undefined;
}

/**
 * The shown steps as read-only messages: one assistant message whose parts are the
 * steps' parts in order, with a step range for each, so the transcript renders as the
 * conversation does (tool runs end at a step boundary, rows of different steps stack
 * tight). Empty messages when nothing survives. `result` is the tool result's summary and
 * status (`omitsLastText`, `unsettled`, `status`; the transcript carries its own
 * `mayHaveNewer`); without it (no status) nothing of the child's last text is replaced.
 * `maxSteps`, when positive, keeps the newest that many steps and drops the oldest at the
 * head, which the view reports as an omission (the server's own `earlierOmitted` is kept);
 * absent or 0 leaves the steps alone. The `running` step counts as the newest step.
 */
export function subagentTranscriptView(
  subagent: WebUiSubagentTranscript | undefined,
  result: SubagentResultShape = {},
  maxSteps?: number,
): SubagentTranscriptView {
  const all = shownSubagentSteps(subagent, result);
  const windowed = maxSteps !== undefined && maxSteps > 0 && all.length > maxSteps;
  const kept = windowed ? all.slice(-maxSteps) : all;
  const parts: WebUiPart[] = [];
  const steps: WebUiMessageStep[] = [];
  for (const step of kept) {
    const startPart = parts.length;
    parts.push(...step.parts);
    steps.push({
      id: step.id,
      startPart,
      endPart: parts.length,
      hasTools: step.parts.some(isToolCall),
    });
  }
  const message: ReadOnlyMessage = {key: 'subagent', role: 'assistant', parts, steps};
  // Only a snapshot that says the child runs has a step still in progress; the renderer
  // leaves a call without its result running only then.
  if (subagent?.running === true) message.isRunning = true;
  return {
    messages: parts.length === 0 ? [] : [message],
    earlierNote: windowed ? SUBAGENT_EARLIER_OMITTED_NOTE : subagentEarlierOmittedNote(subagent),
  };
}

/** The read-only messages of `subagentTranscriptView`, for a caller that has no use for the note. */
export function subagentTranscriptMessages(
  subagent: WebUiSubagentTranscript | undefined,
  result: SubagentResultShape = {},
  maxSteps?: number,
): ReadOnlyMessage[] {
  return subagentTranscriptView(subagent, result, maxSteps).messages;
}

/** The native subagent tool's call names, as the server's `IsSubagentTool` takes them. */
export function isSubagentToolName(name: string): boolean {
  return name === 'subagent' || name === 'native.subagent';
}

/** What the right panel needs to show the subagent section of a tool call. */
export interface SubagentSection {
  /** The settled result's summary; absent while the call has no result. */
  summary?: WebUiSubagentSummary;
  /** The call has its result. */
  settled: boolean;
}

/**
 * The subagent section of a tool block, `undefined` for none. A settled result shows it when
 * it carries a summary (as before). A subagent call that has no result yet shows it too: its
 * child is running (or about to), and waiting for the result is what kept the transcript
 * empty until the child had ended. A settled result without a summary (a child that failed
 * before its first step) has none, so a section shown while the call ran goes away then.
 */
export function subagentSectionOf(
  call: {name: string},
  result: {subagent?: WebUiSubagentSummary} | undefined,
): SubagentSection | undefined {
  if (result === undefined) {
    return isSubagentToolName(call.name) ? {settled: false} : undefined;
  }
  return result.subagent === undefined ? undefined : {summary: result.subagent, settled: true};
}

/**
 * The open transcript's task-tags line, `undefined` when there is no tag to show. Compact
 * JSON keeps every string unambiguous (quotes, commas, newlines); it is shown as plain text.
 */
export function subagentTagsLine(tags: readonly string[] | undefined): string | undefined {
  return tags === undefined || tags.length === 0 ? undefined : `Tags: ${JSON.stringify(tags)}`;
}

/**
 * The transcript button's label. `transcript` is what the open panel last read (undefined
 * while closed, loading or starting: nothing is known then). A running child says so with
 * the steps it has completed; with no summary yet (the call is unsettled), or a summary of
 * zero steps, an unread child is taken to be running, since a result without a step comes
 * only from a handed-off child.
 */
export function subagentTranscriptLabel({
  isOpen,
  summary,
  transcript,
}: {
  isOpen: boolean;
  summary?: WebUiSubagentSummary;
  transcript?: WebUiSubagentTranscript;
}): string {
  const steps = transcript === undefined ? (summary?.steps ?? 0) : completedStepCount(transcript);
  const running = transcript === undefined ? summary === undefined || summary.steps === 0 : transcript.running === true;
  const count = `${steps} ${steps === 1 ? 'step' : 'steps'}`;
  const tail = running ? (steps === 0 ? 'running, no step completed yet' : `running, ${count}`) : count;
  return `${isOpen ? 'Hide' : 'Show'} Transcript · ${tail}`;
}
