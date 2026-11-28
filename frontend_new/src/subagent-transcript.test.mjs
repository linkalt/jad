import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import test from 'node:test';

import {
  SUBAGENT_DONE_TEXT,
  completedSubagentSteps,
  isSubagentToolName,
  subagentEarlierOmittedNote,
  subagentSectionOf,
  subagentTagsLine,
  subagentTranscriptLabel,
  subagentTranscriptMessages,
  subagentTranscriptView,
  subagentWorkingNote,
} from './subagent-transcript.ts';
import {validSubagentSummary, validSubagentTranscript} from './api.ts';

const text = value => [{type: 'text', text: value}];

test('no snapshot or no steps gives nothing', () => {
  assert.deepEqual(completedSubagentSteps(undefined), []);
  assert.deepEqual(completedSubagentSteps({steps: []}), []);
});

test('only completed steps with parts are kept, in order', () => {
  const steps = completedSubagentSteps({
    agent: 'researcher',
    steps: [
      {id: 'a', status: 'completed', parts: text('one')},
      {id: 'b', status: 'running', parts: text('two')},
      {id: 'c', status: 'pending', parts: text('three')},
      {id: 'd', status: 'completed', parts: []},
      {id: 'e', status: 'weird', parts: text('four')},
      {id: 'f', status: 'completed', parts: text('five')},
    ],
  });
  assert.deepEqual(steps.map(step => step.id), ['a', 'f']);
});

test('a malformed snapshot shows nothing instead of throwing', () => {
  assert.deepEqual(completedSubagentSteps({steps: 'no'}), []);
  assert.deepEqual(completedSubagentSteps({steps: [null]}), []);
  assert.deepEqual(completedSubagentSteps({agent: 3, steps: [{id: 'a', status: 'completed', parts: text('x')}]}), []);
  assert.deepEqual(completedSubagentSteps({steps: [{id: 'a', status: 'completed', parts: [{type: 'text'}]}]}), []);
});

const reasoning = value => ({type: 'reasoning', text: value});
const call = callId => ({type: 'tool_call', callId, name: 'read', arguments: '{}'});
const result = callId => ({type: 'tool_result', callId, output: 'ok', status: 'success'});
const step = (id, parts) => ({id, status: 'completed', parts});
const shown = (steps, result) => subagentTranscriptMessages({steps}, result).flatMap(message => message.parts);
// What the tool result says of the child's last text (the server sets the flag from the
// result's own information, webui.SubagentCallOf): a finished or stopped result holds it whole
// and sends no flag (an older server sends none either, and reads the same); a handed-off,
// cut, failed or lost result does not hold it whole and says so. Only a successful result
// has that text replaced by `done`: a timed-out one (status error) holds it whole too, but
// keeps the transcript whole.
const finished = {status: 'success'};
const timedOut = {status: 'error'};
const omitsLastText = {omitsLastText: true, status: 'success'};
const done = text('done');

test('finished: with a tool call, the trailing text-only step (the answer the result shows) becomes done', () => {
  const [message] = subagentTranscriptMessages({
    steps: [step('1', [call('a'), result('a')]), step('2', text('final summary'))],
  }, finished);
  assert.deepEqual(message.parts, [call('a'), result('a'), ...done]);
  assert.deepEqual(message.steps, [
    {id: '1', startPart: 0, endPart: 2, hasTools: true},
    {id: '2', startPart: 2, endPart: 3, hasTools: false},
  ]);
  assert.ok(!JSON.stringify(message).includes('final summary'));
});

test('finished: with a tool call, the trailing step keeps its reasoning and its text becomes done', () => {
  const [message] = subagentTranscriptMessages({
    steps: [step('1', [call('a'), result('a')]), step('2', [reasoning('wrap up'), ...text('final summary')])],
  }, finished);
  assert.deepEqual(message.parts, [call('a'), result('a'), reasoning('wrap up'), ...done]);
  assert.deepEqual(message.steps.map(s => [s.id, s.startPart, s.endPart, s.hasTools]), [
    ['1', 0, 2, true],
    ['2', 2, 4, false],
  ]);
});

test('finished: only the trailing step has its text replaced; earlier text stays', () => {
  assert.deepEqual(
    shown([step('1', [...text('plan'), call('a'), result('a')]), step('2', text('summary'))], finished),
    [...text('plan'), call('a'), result('a'), ...done],
  );
});

test('finished: a trailing step with no text is left as it is, with or without tool calls', () => {
  assert.deepEqual(shown([step('1', [call('a'), result('a')])], finished), [call('a'), result('a')]);
  assert.deepEqual(shown([step('1', [reasoning('r')])], finished), [reasoning('r')]);
});

test('finished: a single tool step with its text keeps the calls and says done', () => {
  assert.deepEqual(shown([step('1', [call('a'), result('a'), ...text('final')])], finished), [call('a'), result('a'), ...done]);
});

test('still running: a handed-off child keeps the text of its last completed step, which is not its end', () => {
  // The child is between steps: its last completed step said what it does next and the
  // result above holds only the run id, so that text is nowhere else.
  const steps = [step('1', [...text('reading the config'), call('a'), result('a')]), step('2', [...text('now the tests'), call('b'), result('b')])];
  assert.deepEqual(shown(steps, omitsLastText), [...text('reading the config'), call('a'), result('a'), ...text('now the tests'), call('b'), result('b')]);
  // Settled and finished, the same text is the result's copy and reads done.
  assert.deepEqual(shown(steps, finished), [...text('reading the config'), call('a'), result('a'), ...done, call('b'), result('b')]);
});

test('handed off: a child that ended after its result was served keeps its answer, which the result never held', () => {
  const steps = [step('1', [call('a'), result('a')]), step('2', [reasoning('wrap up'), ...text('final summary')])];
  const [message] = subagentTranscriptMessages({steps}, omitsLastText);
  assert.deepEqual(message.parts, [call('a'), result('a'), reasoning('wrap up'), ...text('final summary')]);
  assert.deepEqual(message.steps.map(s => [s.id, s.startPart, s.endPart, s.hasTools]), [
    ['1', 0, 2, true],
    ['2', 2, 4, false],
  ]);
  // The same snapshot under a result that came back with the child's end shows done in its place.
  assert.deepEqual(shown(steps, finished), [call('a'), result('a'), reasoning('wrap up'), ...done]);
});

test('finished and cut: a result that holds only the head of the answer leaves the whole answer in the transcript', () => {
  // The result names truncated: it shows the first bytes of the answer, the transcript holds it whole.
  const steps = [step('1', [call('a'), result('a')]), step('2', text('the whole answer, past the cut'))];
  assert.deepEqual(shown(steps, omitsLastText), [call('a'), result('a'), ...text('the whole answer, past the cut')]);
  assert.deepEqual(shown(steps, finished), [call('a'), result('a'), ...done]);
});

test('failed: a result that holds no text of the child leaves its last text in the transcript', () => {
  // A failed result carries only the reason; what the child last wrote is only in the transcript.
  const steps = [step('1', [...text('trying the build'), call('a'), result('a')])];
  assert.deepEqual(shown(steps, {omitsLastText: true, status: 'error'}), [...text('trying the build'), call('a'), result('a')]);
  assert.deepEqual(shown(steps, omitsLastText), [...text('trying the build'), call('a'), result('a')]);
});

test('lost: a result whose text can be a step the snapshot withholds leaves the shown last text in place', () => {
  // The server died while step 3 ran its tool: the result holds step 3's text, the snapshot
  // ends at step 2, whose text is nowhere else.
  const steps = [step('1', [call('a'), result('a')]), step('2', [...text('step two notes'), call('b'), result('b')])];
  assert.deepEqual(shown(steps, omitsLastText), [call('a'), result('a'), ...text('step two notes'), call('b'), result('b')]);
});

test('stopped says done; timed out keeps its text: only a successful result has its last text replaced', () => {
  // Their content is the newest text of a committed step (app/subagent.go:128), and the
  // runner writes a result for every call a cancelled round leaves (session/runner.go:1121),
  // so that step closes and is the snapshot's last one with text.
  const steps = [step('1', [call('a'), result('a')]), step('2', [...text('half done'), call('b'), result('b')])];
  // A stopped child's result is a success, so it reads like a finished one.
  assert.deepEqual(shown(steps, finished), [call('a'), result('a'), ...done, call('b'), result('b')]);
  // A timed-out result is an error that holds the text whole; the transcript is left as it is.
  assert.deepEqual(shown(steps, timedOut), [call('a'), result('a'), ...text('half done'), call('b'), result('b')]);
});

test('without any tool call a finished child ends with done in place of its summary, reasoning kept', () => {
  assert.deepEqual(shown([step('1', [reasoning('think')]), step('2', text('answer'))], finished), [reasoning('think'), ...done]);
  assert.deepEqual(shown([step('1', text('answer'))], finished), done);
  // Reasoning and summary in one step: the reasoning stays, the summary becomes the word.
  assert.deepEqual(shown([step('1', [reasoning('think'), ...text('answer')])], finished), [reasoning('think'), ...done]);
  // Several text parts of the last step are one finish; an earlier step's text is the child's own and stays.
  assert.deepEqual(
    shown([step('1', text('first thoughts')), step('2', [...text('a'), reasoning('r'), ...text('b')])], finished),
    [...text('first thoughts'), ...done, reasoning('r')],
  );
  // The step range still covers the step, so the renderer groups it as before.
  const [message] = subagentTranscriptMessages({steps: [step('1', [reasoning('think'), ...text('answer')])]}, finished);
  assert.deepEqual(message.steps, [{id: '1', startPart: 0, endPart: 2, hasTools: false}]);
  // The word is not the tool result: the result's text never reaches the transcript.
  assert.ok(!JSON.stringify(message).includes('answer'));
});

test('a last text that carries images or files is the child\'s content and is kept', () => {
  for (const extra of [{images: ['a.png']}, {files: ['b.pdf']}]) {
    const parts = [{type: 'text', text: 'answer', ...extra}];
    assert.deepEqual(shown([step('1', parts)], finished), parts);
  }
});

test('a child without a tool call keeps its summary whenever the result is not a success, does not hold it whole or the child is live', () => {
  const steps = [step('1', [reasoning('think')]), step('2', text('answer'))];
  const whole = [reasoning('think'), ...text('answer')];
  assert.deepEqual(shown(steps, omitsLastText), whole);
  assert.deepEqual(shown(steps, timedOut), whole);
  assert.deepEqual(shown(steps, {status: 'unknown'}), whole);
  // No status at all (an unsettled call, or a caller that passes none) replaces nothing.
  assert.deepEqual(shown(steps, {}), whole);
  assert.deepEqual(shown(steps, {unsettled: true}), whole);
  assert.deepEqual(shownWith(steps, true, finished), whole);
  assert.deepEqual(subagentTranscriptMessages({steps, running: true}, finished).flatMap(message => message.parts), whole);
});

test('a finished child with a tool call gets done too, and a non-success one keeps its summary', () => {
  const steps = [step('1', [reasoning('r'), call('a'), result('a')]), step('2', text('final'))];
  assert.deepEqual(shown(steps, finished), [reasoning('r'), call('a'), result('a'), ...done]);
  for (const shape of [timedOut, {status: 'unknown'}, {}, omitsLastText, {omitsLastText: true, status: 'error'}]) {
    assert.deepEqual(shown(steps, shape), [reasoning('r'), call('a'), result('a'), ...text('final')], JSON.stringify(shape));
  }
  // done and images or files: a tool-using child keeps a last text that carries them.
  const withImage = [{type: 'text', text: 'answer', images: ['a.png']}];
  assert.deepEqual(shown([step('1', [call('a'), result('a')]), step('2', withImage)], finished), [call('a'), result('a'), ...withImage]);
});

test('nothing surviving gives no message, so no button renders', () => {
  assert.deepEqual(subagentTranscriptMessages(undefined), []);
  assert.deepEqual(subagentTranscriptMessages({steps: [{id: '1', status: 'running', parts: [call('a')]}]}), []);
  assert.deepEqual(subagentTranscriptMessages({steps: 'no'}), []);
  // A running step of a snapshot that does not say it runs is ignored, not counted as a step.
  assert.deepEqual(shown([step('1', text('x')), {id: '2', status: 'running', parts: [call('a')]}], finished), done);
});

// The snapshot's own bit (webui.SubagentSnapshot.MayHaveNewer): its last step may not be the
// child's newest response, so the result's text may belong to a step it does not show.
const shownWith = (steps, mayHaveNewer, result) =>
  subagentTranscriptMessages(mayHaveNewer === undefined ? {steps} : {steps, mayHaveNewer}, result).flatMap(message => message.parts);

test('a snapshot that may have a newer response keeps its last step\'s text, whatever the result holds', () => {
  // The snapshot stopped at its step limit (or byte budget, or withheld a step): the result's
  // text is a later step's, so step 2's text is shown nowhere else.
  const steps = [step('1', [call('a'), result('a')]), step('2', [...text('step two notes'), call('b'), result('b')])];
  const all = [call('a'), result('a'), ...text('step two notes'), call('b'), result('b')];
  assert.deepEqual(shownWith(steps, true, finished), all);
  assert.deepEqual(shownWith(steps, true, omitsLastText), all);
  const textOnly = [step('1', [call('a'), result('a')]), step('2', text('last shown'))];
  assert.deepEqual(shownWith(textOnly, true, finished), [call('a'), result('a'), ...text('last shown')]);
});

test('a snapshot that does not say so keeps the old rule, bit absent or false', () => {
  const steps = [step('1', [call('a'), result('a')]), step('2', [...text('final'), reasoning('r')])];
  for (const bit of [undefined, false]) {
    assert.deepEqual(shownWith(steps, bit, finished), [call('a'), result('a'), ...done, reasoning('r')], String(bit));
    assert.deepEqual(shownWith(steps, bit, omitsLastText), [call('a'), result('a'), ...text('final'), reasoning('r')], String(bit));
  }
  // A malformed bit that reaches the mapper unchecked keeps text rather than hiding it.
  assert.deepEqual(shownWith(steps, 'yes', finished), [call('a'), result('a'), ...text('final'), reasoning('r')]);
});

// Live: nothing is left out while the parent's call is unsettled or the child still runs.
const live = (steps, extra, result) => subagentTranscriptMessages({steps, ...extra}, result).flatMap(message => message.parts);

test('nothing is replaced while the call is unsettled or the child is running; done replaces the last text of a settled, successful, finished, uncut result', () => {
  const steps = [step('1', [call('a'), result('a')]), step('2', [...text('wrap up'), call('b'), result('b')]), step('3', text('final summary'))];
  const whole = [call('a'), result('a'), ...text('wrap up'), call('b'), result('b'), ...text('final summary')];
  // Unsettled (no result above holds the text): everything shows, even with omitsLastText absent.
  assert.deepEqual(live(steps, {}, {unsettled: true}), whole);
  // Running (the child's last step is not its end): everything shows, though the result is settled and uncut.
  assert.deepEqual(live(steps, {running: true}, finished), whole);
  assert.deepEqual(live(steps, {running: true}, {unsettled: true}), whole);
  // Settled, successful, uncut and finished: only the trailing text becomes done; earlier text stays.
  const replaced = [call('a'), result('a'), ...text('wrap up'), call('b'), result('b'), ...done];
  assert.deepEqual(live(steps, {}, {unsettled: false, status: 'success'}), replaced);
  assert.deepEqual(live(steps, {}, finished), replaced);
  assert.deepEqual(live(steps, {running: false}, {omitsLastText: false, unsettled: false, status: 'success'}), replaced);
  // Without the success status the snapshot stays whole.
  assert.deepEqual(live(steps, {}, {unsettled: false}), whole);
  assert.deepEqual(live(steps, {}, {unsettled: false, status: 'error'}), whole);
});

test('a running child with no completed step shows no message, and a zero-step answer never throws', () => {
  assert.deepEqual(subagentTranscriptMessages({steps: [], running: true}, {unsettled: true}), []);
  assert.deepEqual(subagentTranscriptMessages({steps: [], running: true}, omitsLastText), []);
});

test('the section: a subagent call with no result yet has one; a settled result has one only with a summary', () => {
  for (const name of ['subagent', 'native.subagent']) {
    assert.deepEqual(subagentSectionOf({name}, undefined), {settled: false});
    assert.equal(isSubagentToolName(name), true);
  }
  assert.equal(subagentSectionOf({name: 'read'}, undefined), undefined, 'another tool has no section while it runs');
  assert.equal(isSubagentToolName('profile_message'), false);
  const summary = {steps: 2, omitsLastText: true};
  assert.deepEqual(subagentSectionOf({name: 'subagent'}, {subagent: summary}), {summary, settled: true});
  assert.deepEqual(subagentSectionOf({name: 'subagent'}, {subagent: {steps: 0, omitsLastText: true}}), {summary: {steps: 0, omitsLastText: true}, settled: true});
  // A settled result without a summary (a child that failed before its first step) has none:
  // a section shown while the call ran goes away then, as it always did for a settled call.
  assert.equal(subagentSectionOf({name: 'subagent'}, {}), undefined);
  assert.equal(subagentSectionOf({name: 'read'}, {subagent: undefined}), undefined);
});

test('the label: running with no step completed yet, running with a count, or the settled count', () => {
  const label = input => subagentTranscriptLabel(input);
  // Unsettled, nothing read yet (closed, loading or starting).
  assert.equal(label({isOpen: false}), 'Show Transcript · running, no step completed yet');
  assert.equal(label({isOpen: true}), 'Hide Transcript · running, no step completed yet');
  // A handed-off child with a summary of no step is running until the panel says otherwise.
  assert.equal(label({isOpen: false, summary: {steps: 0, omitsLastText: true}}), 'Show Transcript · running, no step completed yet');
  // A summary with steps is the count, as before.
  assert.equal(label({isOpen: false, summary: {steps: 1}}), 'Show Transcript · 1 step');
  assert.equal(label({isOpen: true, summary: {steps: 7}}), 'Hide Transcript · 7 steps');
  // Open and read: the transcript's own count and running bit.
  assert.equal(label({isOpen: true, transcript: {steps: [], running: true}}), 'Hide Transcript · running, no step completed yet');
  assert.equal(label({isOpen: true, transcript: {steps: [step('1', text('a'))], running: true}}), 'Hide Transcript · running, 1 step');
  assert.equal(label({isOpen: true, summary: {steps: 0}, transcript: {steps: [step('1', text('a')), step('2', text('b'))], running: true}}), 'Hide Transcript · running, 2 steps');
  assert.equal(label({isOpen: true, summary: {steps: 2}, transcript: {steps: [step('1', text('a')), step('2', text('b'))]}}), 'Hide Transcript · 2 steps');
  // A handed-off child that ended with no step says so once it has been read.
  assert.equal(label({isOpen: true, summary: {steps: 0}, transcript: {steps: []}}), 'Hide Transcript · 0 steps');
});

test('a snapshot that omits earlier steps says so, in any form the server might send', () => {
  const note = 'Earlier steps are not shown.';
  const steps = [step('9', text('late'))];
  assert.equal(subagentEarlierOmittedNote({steps, earlierOmitted: true}), note);
  // Anything but an absent field or an explicit false counts as set, as for mayHaveNewer.
  assert.equal(subagentEarlierOmittedNote(validSubagentTranscript({steps, earlierOmitted: 'yes'})), note);
  assert.equal(subagentEarlierOmittedNote(validSubagentTranscript({steps, earlierOmitted: true})), note);
  assert.equal(subagentEarlierOmittedNote(validSubagentTranscript({steps, earlierOmitted: false})), undefined);
  assert.equal(subagentEarlierOmittedNote(validSubagentTranscript({steps})), undefined);
  assert.equal(subagentEarlierOmittedNote(undefined), undefined);
  // The server's body for a window with no line start: no step, the flag set.
  const empty = validSubagentTranscript(JSON.parse('{"steps":[],"earlierOmitted":true}'));
  assert.equal(subagentEarlierOmittedNote(empty), note);
  assert.deepEqual(subagentTranscriptMessages(empty), []);
});

test('the working line does not number a step when earlier steps were left out', () => {
  const steps = [step('1.9', text('x'))];
  assert.equal(subagentWorkingNote({steps, running: true}), 'Working on step 2…');
  assert.equal(subagentWorkingNote({steps, running: true, earlierOmitted: true}), 'Working on the next step…');
});

// The panel itself is not rendered here (it needs the poller and the whole transcript
// renderer), so its wiring is pinned in the source: the note comes from the view (the snapshot or the window), sits
// above the transcript, and the running line is the one that knows about omitted steps.
test('the panel shows the omission note above the transcript and uses the working line', () => {
  const source = readFileSync(new URL('./components/SubagentTranscript.tsx', import.meta.url), 'utf8');
  // The note is the view's: set when the server or the step window left earlier steps out.
  assert.match(source, /const \{messages, earlierNote\} = useMemo\(/);
  assert.match(source, /appConfig\.subagent_transcript_step_window/);
  const note = source.indexOf('{earlierNote !== undefined && (');
  const empty = source.indexOf('No steps to show.');
  const body = source.indexOf('<ReadOnlyTranscript messages={messages} />');
  assert.ok(note > 0 && note < empty && empty < body, 'the note comes before the empty line and the transcript');
  assert.match(source, /\{subagentWorkingNote\(transcript\)\}/);
  assert.doesNotMatch(source, /Working on step \{/);
});

test('validSubagentSummary: tags kept as an owned copy; malformed tags drop only the tags; base rules unchanged', () => {
  const tags = ['a', 'b'];
  const input = {agent: 'explore', steps: 2, omitsLastText: false, tags};
  const out = validSubagentSummary(input);
  assert.deepEqual(out, input);
  assert.notEqual(out, input);
  assert.notEqual(out.tags, tags);
  tags.push('c');
  assert.deepEqual(out.tags, ['a', 'b']);
  assert.deepEqual(validSubagentSummary({steps: 0}), {steps: 0});
  assert.deepEqual(validSubagentSummary({steps: 1, tags: []}), {steps: 1, tags: []});
  for (const bad of [null, 'a', 7, {a: 1}, ['a', 1], ['a', null], [['a']]]) {
    const malformed = {agent: 'x', steps: 3, tags: bad};
    assert.deepEqual(validSubagentSummary(malformed), {agent: 'x', steps: 3});
    assert.deepEqual(malformed.tags, bad, 'the caller\'s value is not changed');
  }
  for (const base of [null, 'x', {steps: -1, tags: ['a']}, {steps: 1.5, tags: ['a']}, {agent: 3, steps: 1, tags: ['a']}, {steps: 1, omitsLastText: 'y', tags: ['a']}]) {
    assert.equal(validSubagentSummary(base), undefined);
  }
});

test('the tags line is compact JSON, only for a nonempty list, and plain text', () => {
  assert.equal(subagentTagsLine(undefined), undefined);
  assert.equal(subagentTagsLine([]), undefined);
  assert.equal(subagentTagsLine(['a', 'b']), 'Tags: ["a","b"]');
  assert.equal(subagentTagsLine(['q"\\', 'x,y', 'l1\nl2', 'é', '<b>&amp;</b>']), 'Tags: ["q\\"\\\\","x,y","l1\\nl2","é","<b>&amp;</b>"]');
});

test('the section keeps the summary as is: tags alone never create one', () => {
  assert.equal(subagentSectionOf({name: 'web_search'}, {}), undefined);
  assert.deepEqual(subagentSectionOf({name: 'subagent'}, {subagent: {steps: 1, tags: ['a']}}), {summary: {steps: 1, tags: ['a']}, settled: true});
});

test('the panel validates once, reads every summary field from the validated value, and shows the tags line in the open body only when there are tags', () => {
  const source = readFileSync(new URL('./components/SubagentTranscript.tsx', import.meta.url), 'utf8');
  assert.match(source, /const validSummary = summary === undefined \? undefined : validSubagentSummary\(summary\);/);
  assert.match(source, /tags=\{validSummary\?\.tags\}/);
  assert.match(source, /summarySteps: validSummary\?\.steps \?\? 0,/);
  assert.match(source, /summary: validSummary,/);
  assert.doesNotMatch(source, /summary\?\.(agent|steps|omitsLastText|tags)/);
  assert.match(source, /const tagsLine = subagentTagsLine\(tags\);/);
  const heading = source.indexOf("'Subagent transcript'}");
  const line = source.indexOf('{tagsLine !== undefined && (');
  const loading = source.indexOf("state.phase === 'loading'");
  assert.ok(heading > 0 && heading < line && line < loading, 'the tags line sits under the heading');
  assert.doesNotMatch(source, /dangerouslySetInnerHTML/);
});

test('a finished child with only hosted tool parts keeps them and replaces the trailing text with done', () => {
  const hosted = {type: 'hosted_tool', callId: 'h', name: 'web_search', status: 'completed', raw: '{"q":1}'};
  const parts = shown(
    [{id: 'a', status: 'completed', parts: [hosted, {type: 'text', text: 'final'}]}],
    finished,
  );
  assert.deepEqual(parts, [hosted, ...done]);
  const [message] = subagentTranscriptMessages(
    {steps: [{id: 'a', status: 'completed', parts: [hosted, {type: 'text', text: 'final'}]}]},
    finished,
  );
  assert.equal(message.steps[0].hasTools, true);
});

test('a mixed child keeps hosted tool parts beside tool calls', () => {
  const hosted = {type: 'hosted_tool', callId: 'h', name: 'web_search', status: 'completed'};
  const call = {type: 'tool_call', callId: 'c', name: 'read', arguments: '{}'};
  const parts = shown([{id: 'a', status: 'completed', parts: [hosted, call, {type: 'text', text: 'x'}]}], finished);
  assert.deepEqual(parts, [hosted, call, ...done]);
});

// Live: the snapshot's `running` step holds the parts of the response the child is on that
// have finished (the server never sends a token stream), and shows only while `running` is set.
const liveStep = (parts, id = 'live') => ({id, status: 'running', parts});

test('live: a running child shows the finished reasoning of its current response at once', () => {
  const steps = [step('1', [call('a'), result('a')]), liveStep([reasoning('weighing options')])];
  const [message] = subagentTranscriptMessages({steps, running: true}, finished);
  assert.deepEqual(message.parts, [call('a'), result('a'), reasoning('weighing options')]);
  assert.deepEqual(message.steps.map(s => [s.id, s.startPart, s.endPart, s.hasTools]), [
    ['1', 0, 2, true],
    ['live', 2, 3, false],
  ]);
  assert.equal(message.isRunning, true);
  // The very first response: no completed step yet, only the live one.
  const [first] = subagentTranscriptMessages({steps: [liveStep([reasoning('first thoughts')])], running: true}, {unsettled: true});
  assert.deepEqual(first.parts, [reasoning('first thoughts')]);
  assert.equal(first.isRunning, true);
});

test('live: a running step shows only in a snapshot that says the child runs, and only with parts', () => {
  const steps = [step('1', text('one')), liveStep([reasoning('r')])];
  assert.deepEqual(shown(steps, {unsettled: true}), text('one'));
  assert.deepEqual(subagentTranscriptMessages({steps, running: false}, {unsettled: true}).flatMap(m => m.parts), text('one'));
  assert.equal(subagentTranscriptMessages({steps}, {unsettled: true})[0].isRunning, undefined);
  assert.deepEqual(subagentTranscriptMessages({steps: [liveStep([])], running: true}, {unsettled: true}), []);
  // A pending or unknown step is never shown, running or not.
  assert.deepEqual(subagentTranscriptMessages({steps: [{id: 'p', status: 'pending', parts: text('x')}], running: true}), []);
  // Completed-step helper keeps its contract: only completed steps.
  assert.deepEqual(completedSubagentSteps({steps, running: true}).map(s => s.id), ['1']);
});

test('live: nothing is replaced by done while the child runs, whatever the result says', () => {
  const steps = [step('1', [call('a'), result('a')]), liveStep(text('thinking aloud'))];
  assert.deepEqual(
    subagentTranscriptMessages({steps, running: true}, finished).flatMap(m => m.parts),
    [call('a'), result('a'), ...text('thinking aloud')],
  );
});

test('the label and the working line count completed steps, not the live one', () => {
  const live1 = {steps: [liveStep([reasoning('r')])], running: true};
  assert.equal(subagentTranscriptLabel({isOpen: true, transcript: live1}), 'Hide Transcript · running, no step completed yet');
  assert.equal(subagentWorkingNote(live1), 'Working on step 1…');
  const live2 = {steps: [step('1', text('a')), liveStep([reasoning('r')])], running: true};
  assert.equal(subagentTranscriptLabel({isOpen: true, transcript: live2}), 'Hide Transcript · running, 1 step');
  assert.equal(subagentWorkingNote(live2), 'Working on step 2…');
  assert.equal(subagentWorkingNote({...live2, earlierOmitted: true}), 'Working on the next step…');
});

// Head truncation: the panel keeps the newest `maxSteps` steps and says so above them.
const numbered = (count, extra = {}) =>
  Array.from({length: count}, (_, i) => ({id: String(i + 1), status: 'completed', parts: text(`step ${i + 1}`), ...extra}));
const view = (steps, result, maxSteps, snapshot = {}) => subagentTranscriptView({steps, ...snapshot}, result, maxSteps);
const ids = v => v.messages.flatMap(m => m.steps.map(s => s.id));
const NOTE = 'Earlier steps are not shown.';

test('window: five steps fit; the sixth drops the oldest and leaves the note at the head', () => {
  const five = view(numbered(5), omitsLastText, 5);
  assert.deepEqual(ids(five), ['1', '2', '3', '4', '5']);
  assert.equal(five.earlierNote, undefined);
  const six = view(numbered(6), omitsLastText, 5);
  assert.deepEqual(ids(six), ['2', '3', '4', '5', '6']);
  assert.equal(six.earlierNote, NOTE);
  // The kept steps' ranges start at zero again and cover the kept parts exactly.
  assert.deepEqual(six.messages[0].steps.map(s => [s.startPart, s.endPart]), [[0, 1], [1, 2], [2, 3], [3, 4], [4, 5]]);
  assert.deepEqual(six.messages[0].parts, [2, 3, 4, 5, 6].flatMap(n => text(`step ${n}`)));
});

test('window: the sixth step as a live step or a finished one with done keeps the newest five', () => {
  const live6 = view([...numbered(5), liveStep([reasoning('sixth, live')], '6')], {unsettled: true}, 5, {running: true});
  assert.deepEqual(ids(live6), ['2', '3', '4', '5', '6']);
  assert.equal(live6.earlierNote, NOTE);
  assert.deepEqual(live6.messages[0].parts.at(-1), reasoning('sixth, live'));
  assert.equal(live6.messages[0].isRunning, true);
  const done6 = view(numbered(6), finished, 5);
  assert.deepEqual(ids(done6), ['2', '3', '4', '5', '6']);
  assert.equal(done6.earlierNote, NOTE);
  assert.deepEqual(done6.messages[0].parts.at(-1), {type: 'text', text: 'done'});
});

test('window: 0 or no window keeps every step; the server\'s own omission note is kept either way', () => {
  for (const maxSteps of [0, undefined]) {
    const all = view(numbered(8), omitsLastText, maxSteps);
    assert.deepEqual(ids(all), ['1', '2', '3', '4', '5', '6', '7', '8']);
    assert.equal(all.earlierNote, undefined);
  }
  // The server dropped its oldest steps already: the note shows with no window, and with one.
  assert.equal(view(numbered(3), omitsLastText, 0, {earlierOmitted: true}).earlierNote, NOTE);
  assert.equal(view(numbered(3), omitsLastText, 5, {earlierOmitted: true}).earlierNote, NOTE);
  assert.equal(view(numbered(7), omitsLastText, 5, {earlierOmitted: true}).earlierNote, NOTE);
  // A window of one keeps the newest step only.
  assert.deepEqual(ids(view(numbered(3), omitsLastText, 1)), ['3']);
  // Nothing to show, nothing omitted: no message and no note.
  assert.deepEqual(view([], omitsLastText, 5), {messages: [], earlierNote: undefined});
  assert.deepEqual(subagentTranscriptView(undefined), {messages: [], earlierNote: undefined});
});

test('window: the message helper applies the same window', () => {
  const messages = subagentTranscriptMessages({steps: numbered(7)}, omitsLastText, 5);
  assert.deepEqual(messages[0].steps.map(s => s.id), ['3', '4', '5', '6', '7']);
});

test('done: only a successful, settled, finished, uncut result with no newer response has its last text replaced', () => {
  const steps = [step('1', [call('a'), result('a')]), step('2', [reasoning('r'), ...text('final')])];
  const expectDone = [call('a'), result('a'), reasoning('r'), ...done];
  const whole = [call('a'), result('a'), reasoning('r'), ...text('final')];
  assert.deepEqual(shown(steps, finished), expectDone);
  // Tool-free children too.
  assert.deepEqual(shown([step('1', text('only text'))], finished), done);
  for (const status of ['error', 'unknown', undefined]) {
    assert.deepEqual(shown(steps, {status}), whole, String(status));
  }
  assert.deepEqual(shown(steps, {...finished, omitsLastText: true}), whole);
  assert.deepEqual(shown(steps, {...finished, unsettled: true}), whole);
  assert.deepEqual(shownWith(steps, true, finished), whole);
  // Images and files stay, with the reasoning.
  for (const extra of [{images: ['i.png']}, {files: ['f.txt']}]) {
    const kept = [reasoning('r'), {type: 'text', text: 'final', ...extra}];
    assert.deepEqual(shown([step('1', kept)], finished), kept);
  }
});

test('the done word is lowercase', () => {
  assert.equal(SUBAGENT_DONE_TEXT, 'done');
});
