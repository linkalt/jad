import assert from 'node:assert/strict';
import {mkdirSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import test from 'node:test';

async function withDom(run) {
  const {JSDOM} = await import('jsdom');
  const React = (await import('react')).default;
  const {createRoot} = await import('react-dom/client');
  const dom = new JSDOM('<!doctype html><html><body><div id="root"></div></body></html>', {
    url: 'http://localhost/',
  });
  const saved = {};
  const set = (k, v) => {
    saved[k] = Object.getOwnPropertyDescriptor(globalThis, k);
    Object.defineProperty(globalThis, k, {value: v, configurable: true, writable: true});
  };
  for (const k of [
    'window',
    'document',
    'HTMLElement',
    'HTMLTextAreaElement',
    'HTMLButtonElement',
    'Element',
    'Node',
    'SVGElement',
    'MutationObserver',
    'CSS',
    'MouseEvent',
    'KeyboardEvent',
    'Event',
  ]) {
    if (dom.window[k]) {
      set(k, dom.window[k]);
    }
  }
  set('IS_REACT_ACT_ENVIRONMENT', true);
  set('requestAnimationFrame', f => setTimeout(f, 0));
  set('cancelAnimationFrame', clearTimeout);

  let root;
  try {
    root = createRoot(document.getElementById('root'));
    await run({dom, React, root});
  } finally {
    if (root) {
      await React.act(() => root.unmount());
    }
    dom.window.close();
    for (const [k, d] of Object.entries(saved)) {
      if (d) {
        Object.defineProperty(globalThis, k, d);
      } else {
        delete globalThis[k];
      }
    }
  }
}

/** Stands in for the shared markdown renderer, so the panel's own text is what is read. */
const MARKDOWN_STUB = `
import React from 'react';
export function MarkdownText({children}) {
  return React.createElement('div', {'data-testid': 'markdown'}, children);
}
`;

/** The panel shell, stubbed so the test is about the wait panel's own content. */
const PANEL_SHELL_STUB = `
import React from 'react';
export function FloatingPanel({label, title, subtitle, onClose, footer, children}) {
  return React.createElement(
    'div',
    {role: 'complementary', 'aria-label': label, 'data-floating-panel': ''},
    React.createElement('div', {'data-testid': 'panel-title'}, title),
    subtitle === undefined ? null : React.createElement('div', {'data-testid': 'panel-subtitle'}, subtitle),
    React.createElement('button', {type: 'button', 'data-testid': 'panel-close', onClick: onClose}, 'Hide'),
    React.createElement('div', null, children),
    footer === undefined ? null : React.createElement('div', {'data-testid': 'panel-footer'}, footer),
  );
}
`;

test('WaitMessagesPanel sends a release while a wait can be stopped, steers a running turn, and goes read-only once the wait has finished', async () => {
  const {transformWithOxc} = await import('vite');
  const scratch = new URL('../node_modules/.cache/wait-panel-ui-test/', import.meta.url);
  mkdirSync(scratch, {recursive: true});
  try {
    const panelSrc = readFileSync(new URL('./components/WaitMessagesPanel.tsx', import.meta.url), 'utf8')
      .replace("from '../wait-controls'", `from ${JSON.stringify(new URL('./wait-controls.ts', import.meta.url).href)}`)
      .replace("from './FloatingPanel'", `from ${JSON.stringify(new URL('FloatingPanel.mjs', scratch).href)}`)
      .replace("from './MarkdownText'", `from ${JSON.stringify(new URL('MarkdownText.mjs', scratch).href)}`);
    // Messages are model-written markdown: they must not be printed as source.
    assert.match(panelSrc, /<MarkdownText density="compact" contentWidth="100%"/);
    assert.equal(panelSrc.includes('<Text type="body">'), false);
    const compiled = await transformWithOxc(panelSrc, 'WaitMessagesPanel.tsx', {jsx: {runtime: 'automatic'}});
    writeFileSync(new URL('WaitMessagesPanel.mjs', scratch), compiled.code);
    writeFileSync(new URL('FloatingPanel.mjs', scratch), PANEL_SHELL_STUB);
    writeFileSync(new URL('MarkdownText.mjs', scratch), MARKDOWN_STUB);

    await withDom(async ({dom, React, root}) => {
      const {WaitMessagesPanel} = await import(new URL('WaitMessagesPanel.mjs', scratch).href);

      const closedCalls = [];
      const releaseCalls = [];
      const steerCalls = [];
      const draftChanges = [];
      const activeWait = {
        wait_id: 'w_1',
        call_id: 'call_1',
        effective_wait_ms: 60000,
        started_at: new Date(Date.now() - 5000).toISOString(),
        deadline_at: new Date(Date.now() + 45000).toISOString(),
        can_stop: true,
        messages: 'Still compiling step 2',
      };
      const baseProps = {
        maxMessageBytes: 8192,
        deadlineTickMs: 1000,
        region: {},
        onChangeDraft: value => draftChanges.push(value),
        onSubmitRelease: id => releaseCalls.push(id),
        onSubmitSteer: () => steerCalls.push(true),
        onClose: () => closedCalls.push(true),
      };
      const render = props => React.act(() => root.render(React.createElement(WaitMessagesPanel, props)));
      const buttonNamed = label =>
        [...document.querySelectorAll('button')].find(b => b.textContent.trim() === label);

      // The panel shows the wait's conversation on the pane's right edge.
      await render({
        ...baseProps,
        box: {
          isOpen: true,
          callId: 'call_1',
          waitId: 'w_1',
          selectedMessages: 'Still compiling step 2',
          draft: '',
          isSubmitting: false,
          error: null,
          seenReplySeq: 1,
          thread: [{id: 'u1', role: 'user', text: 'ETA?'}],
          canMessage: true,
        },
        activeWait,
        callMessages: 'Still compiling step 2',
      });
      assert.equal(document.querySelector('[aria-label="Async messages"]') !== null, true);
      assert.equal(document.querySelector('[data-testid="panel-title"]').textContent, 'Async messages');
      assert.match(document.querySelector('[data-testid="panel-subtitle"]').textContent, /left$/);
      const bodyText = document.body.textContent;
      assert.match(bodyText, /ETA\?/);
      assert.match(bodyText, /Still compiling step 2/);
      assert.equal(document.querySelectorAll('[data-testid="markdown"]').length, 2);
      assert.match(bodyText, /Background handles will keep running/);

      // Mode 1: a stoppable wait with an empty draft stops it.
      const stopWait = buttonNamed('Stop wait');
      assert.ok(stopWait);
      assert.equal(stopWait.disabled, false);
      await React.act(() => {
        stopWait.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.deepEqual(releaseCalls, ['w_1']);

      // Mode 1 with text sends it with the release.
      await render({
        ...baseProps,
        box: {
          isOpen: true,
          callId: 'call_1',
          waitId: 'w_1',
          selectedMessages: 'Still compiling step 2',
          draft: 'ETA?',
          isSubmitting: false,
          error: null,
          seenReplySeq: 1,
          thread: [],
          canMessage: true,
        },
        activeWait,
        callMessages: 'Still compiling step 2',
      });
      const sendAndStop = buttonNamed('Send & stop wait');
      assert.ok(sendAndStop);
      await React.act(() => {
        sendAndStop.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.deepEqual(releaseCalls, ['w_1', 'w_1']);
      const textarea = document.querySelector('textarea');
      assert.ok(textarea);
      assert.notEqual(textarea.readOnly, true);
      assert.equal(textarea.getAttribute('aria-disabled'), null);

      // Mode 2: the run is still going without a stoppable wait -> the message steers it.
      await render({
        ...baseProps,
        box: {
          isOpen: true,
          callId: 'call_1',
          selectedMessages: 'Still compiling step 2',
          draft: 'Steer question',
          isSubmitting: false,
          error: null,
          seenReplySeq: 1,
          thread: [{id: 'u1', role: 'user', text: 'ETA?'}],
          canMessage: true,
        },
        activeWait: undefined,
        callMessages: 'Still compiling step 2',
      });
      assert.equal(document.querySelector('[data-testid="panel-subtitle"]').textContent, 'Run active');
      assert.match(document.body.textContent, /Send a message to steer the agent/);
      const steerInput = document.querySelector('textarea');
      assert.notEqual(steerInput.readOnly, true);
      assert.equal(steerInput.getAttribute('aria-disabled'), null);
      const steerSend = buttonNamed('Send');
      assert.ok(steerSend);
      assert.equal(steerSend.disabled, false);
      await React.act(() => {
        steerSend.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.equal(steerCalls.length, 1);

      // Mode 3: the wait has finished and no run is left -> the input is disabled.
      await render({
        ...baseProps,
        box: {
          isOpen: true,
          callId: 'call_1',
          selectedMessages: 'Still compiling step 2',
          draft: 'Follow-up turn',
          isSubmitting: false,
          error: 'the async wait has already finished',
          seenReplySeq: 1,
          thread: [{id: 'u1', role: 'user', text: 'ETA?'}],
          canMessage: false,
        },
        activeWait: undefined,
        callMessages: 'Still compiling step 2',
      });
      assert.equal(document.querySelector('[data-testid="panel-subtitle"]').textContent, 'Wait finished');
      assert.match(document.body.textContent, /nothing left to stop or steer/);
      assert.match(document.body.textContent, /the async wait has already finished/);
      const finishedInput = document.querySelector('textarea');
      assert.ok(finishedInput);
      // Astryx disables a textarea with `readOnly` + `aria-disabled`, not the attribute.
      assert.equal(finishedInput.readOnly, true);
      assert.equal(finishedInput.getAttribute('aria-disabled'), 'true');
      assert.equal(finishedInput.value, 'Follow-up turn');
      const finishedSend = buttonNamed('Send');
      assert.ok(finishedSend);
      assert.equal(finishedSend.disabled || finishedSend.getAttribute('aria-disabled') === 'true', true);
      const steerCallsBefore = steerCalls.length;
      await React.act(() => {
        finishedSend.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.equal(steerCalls.length, steerCallsBefore);
      // The thread itself stays readable.
      assert.match(document.body.textContent, /Still compiling step 2/);

      // The panel's own close hides it and leaves the box alone (App keeps the thread).
      const closeButton = document.querySelector('[data-testid="panel-close"]');
      await React.act(() => {
        closeButton.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.equal(closedCalls.length, 1);
    });
  } finally {
    rmSync(scratch, {recursive: true, force: true});
  }
});

test('TranscriptParts async row shows one stop icon that opens the messages panel and turns accent while messages exist', async () => {
  const {transformWithOxc} = await import('vite');
  const scratch = new URL('../node_modules/.cache/wait-parts-ui-test/', import.meta.url);
  mkdirSync(scratch, {recursive: true});
  try {
    const partsSrc = readFileSync(new URL('./components/TranscriptParts.tsx', import.meta.url), 'utf8');
    const groupSrc = partsSrc.slice(
      partsSrc.indexOf('function ToolGroupRow('),
      partsSrc.indexOf('function WebUiActivityGroup('),
    );
    // The row builder itself, so the action's inline slot is the real one.
    const toolCallItemSrc = partsSrc.slice(
      partsSrc.indexOf('export function toolCallItem('),
      partsSrc.indexOf('/** One tool call with its arguments and result'),
    );
    const activityGroupSrc = partsSrc.slice(
      partsSrc.indexOf('function WebUiActivityGroup('),
      partsSrc.indexOf('export function WebUiParts('),
    );
    assert.ok(groupSrc.includes('holdsWaitControl'));
    assert.ok(activityGroupSrc.includes('WaitControlsContext'));
    // One control, not two: the stop icon carries the message state in its colour.
    assert.ok(activityGroupSrc.includes('<Icon icon="stop"'));
    assert.ok(activityGroupSrc.includes("showMessages ? 'accent' : 'secondary'"));
    assert.ok(activityGroupSrc.includes('data-wait-messages={showMessages ?'));
    assert.equal(activityGroupSrc.includes('you have messages'), false);
    assert.equal(activityGroupSrc.includes('<Button'), false);
    // Small and inline: a ghost glyph inside the call's own row (its `stats`
    // slot), not a full-width row with the control pushed to its far edge.
    assert.ok(activityGroupSrc.includes('variant="ghost"'));
    assert.ok(activityGroupSrc.includes('icon={<Icon icon="stop" size="xsm"'));
    assert.ok(activityGroupSrc.includes('xstyle={styles.waitStopControl}'));
    assert.ok(
      activityGroupSrc.includes('waitControlAction(call, callMessages, releaseRecordOf(result))'),
      'the row reads the conversation record out of the call\'s own result',
    );
    // A stored session keeps no live messages: the record in the result is the
    // only place the user's own message is left.
    assert.ok(
      activityGroupSrc.includes('result.conversation ?? parseAsyncWaitReleaseRecord(result.output)'),
      'the structured record comes first, the result text is the v1 fallback',
    );
    assert.ok(activityGroupSrc.includes('waitControl.onOpenWaitBox(call.callId, messages, release)'));
    assert.equal(activityGroupSrc.includes('StackItem size="fill"'), false);
    // A tight box around the glyph: its own surface and border, capped so the
    // stock icon-button square cannot leave the glyph floating in empty space.
    const stopControlStyle = partsSrc.slice(
      partsSrc.indexOf('waitStopControl: {'),
      partsSrc.indexOf('// The first call of a group shrinks'),
    );
    assert.ok(stopControlStyle.includes("backgroundColor: colorVars['--color-neutral']"));
    assert.equal(stopControlStyle.includes('borderColor:'), true);
    for (const side of ['width', 'minWidth', 'height', 'minHeight']) {
      assert.ok(
        stopControlStyle.includes(`${side}: spacingVars['--spacing-5']`),
        `the stop control's ${side} caps the button at the row's scale`,
      );
    }
    assert.ok(stopControlStyle.includes("padding: spacingVars['--spacing-0']"));

    const harness = `
      import React, {Fragment, useContext, useId, useState} from 'react';
      import {Button, ChatToolCalls, HStack, Icon, IconButton, StackItem, Text, VStack} from '@astryxdesign/core';
      import * as stylex from '@stylexjs/stylex';
      import {toolGroupLayout} from ${JSON.stringify(new URL('./tool-group.ts', import.meta.url).href)};
      import {findActiveWaitForCall, parseAsyncWaitReleaseRecord, resolveAsyncCallMessages} from ${JSON.stringify(new URL('./wait-controls.ts', import.meta.url).href)};
      import {WaitControlsContext} from ${JSON.stringify(new URL('./components/wait-controls-context.ts', import.meta.url).href)};
      import {ActivityPanelContext} from ${JSON.stringify(new URL('./components/activity-panel.ts', import.meta.url).href)};
      const styles = {groupedActivity: {}, groupHeaderCall: {}, activityTrigger: {}, groupToggle: {}, activityGroup: {}, toolCallsFlush: {}, waitStopControl: {}};
      const toolCallStatus = r => r ? (r.status === 'error' ? 'error' : 'complete') : 'running';
      const toolTitleBudgetPx = () => 0;
      const toolTarget = () => '';
      const partialToolTarget = () => '';
      ${toolCallItemSrc}
      const hasToolResultImages = () => false;
      const ToolResultImages = () => null;
      const OrphanToolResultBlock = () => null;
      const ReasoningBlock = () => null;
      const ActivityRow = ({children, detail, expandGroup}) => {
        const control = useContext(ActivityPanelContext);
        return (
          <div role="button" tabIndex={0} onClick={() => expandGroup ? expandGroup.expand() : control?.toggle(detail, null)}>
            {children}
          </div>
        );
      };
      ${groupSrc}
      ${activityGroupSrc}
      export {ToolGroupRow, WebUiActivityGroup, WaitControlsContext, ActivityPanelContext};
    `;
    const compiled = await transformWithOxc(harness, 'parts-harness.tsx', {jsx: {runtime: 'automatic'}});
    writeFileSync(new URL('parts-harness.mjs', scratch), compiled.code);

    await withDom(async ({dom, React, root}) => {
      const {WebUiActivityGroup, WaitControlsContext, ActivityPanelContext} = await import(
        new URL('parts-harness.mjs', scratch).href
      );

      const openedBoxes = [];
      const panelToggles = [];
      const groupWith = asyncArguments => ({
        type: 'tools',
        items: [
          {index: 0, part: {type: 'tool_call', callId: 'c_read', name: 'read', arguments: '{}'}},
          {index: 1, part: {type: 'tool_result', callId: 'c_read', status: 'success', output: 'ok'}},
          {
            index: 2,
            part: {
              type: 'tool_call',
              callId: 'c_async',
              name: 'async',
              partial: false,
              arguments: JSON.stringify(asyncArguments),
            },
          },
        ],
      });
      const group = groupWith({action: 'wait', wait_ms: 60000, messages: 'Checking tests'});
      const silentGroup = groupWith({action: 'wait', wait_ms: 60000});
      /** The same call once its wait is over, with what the user said back in its result. */
      const finishedGroup = {
        type: 'tools',
        items: [
          {
            index: 0,
            part: {
              type: 'tool_call',
              callId: 'c_async',
              name: 'async',
              partial: false,
              arguments: JSON.stringify({action: 'wait', wait_ms: 60000}),
            },
          },
          {
            index: 1,
            part: {
              type: 'tool_result',
              callId: 'c_async',
              status: 'success',
              output: [
                '{"id":"c_async","status":"ok","summary":"User stopped this async wait"}',
                '',
                '--- INFORMATION ---',
                'action: wait',
                'pending: 1',
                'conversation: {"elapsed_ms":28557,"message":"search omniroute","reason":"user_released_wait","remaining_ms":271442}',
              ].join('\n'),
            },
          },
        ],
      };
      const waitControls = {
        turn_id: 't1',
        seq: 1,
        active: [{
          wait_id: 'w_1',
          call_id: 'c_async',
          effective_wait_ms: 60000,
          started_at: '2026-01-01T00:00:00Z',
          deadline_at: '2026-01-01T00:01:00Z',
          can_stop: true,
          messages: 'Checking tests',
        }],
        call_messages: {c_async: 'Checking tests'},
      };
      const renderGroup = (state, activityGroup = group) => React.act(() =>
        root.render(
          React.createElement(
            ActivityPanelContext.Provider,
            {value: {openKey: undefined, toggle: d => panelToggles.push(d.key), update: () => {}}},
            React.createElement(
              WaitControlsContext.Provider,
              {value: {waitControls: state, onOpenWaitBox: (callId, msg, release) => openedBoxes.push({callId, msg, release})}},
              React.createElement(WebUiActivityGroup, {
                group: activityGroup,
                scope: 'live',
                rowWidthPx: 600,
                isStreaming: true,
              }),
            ),
          ),
        ),
      );
      const stopIconButton = () => {
        const buttons = [...document.querySelectorAll('button')];
        assert.equal(buttons.length, 1, 'the async call shows one control, not two');
        return buttons[0];
      };

      // The wait is running and has messaged: one stop icon, marked as carrying messages.
      await renderGroup(waitControls);
      let stopButton = stopIconButton();
      assert.equal(stopButton.getAttribute('aria-label'), 'You have messages from this async wait — open the messages panel');
      assert.equal(stopButton.getAttribute('data-wait-messages'), 'true');
      assert.ok(stopButton.querySelector('svg'), 'the control is the stop glyph');

      await React.act(() => {
        stopButton.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.deepEqual(openedBoxes, [{callId: 'c_async', msg: 'Checking tests', release: undefined}]);
      assert.equal(panelToggles.length, 0, 'the stop icon opens the messages panel, never the tool result panel');

      // A wait that is over keeps its control while its result holds the
      // conversation: the panel is the only way back to what the user said.
      await renderGroup({turn_id: 't1', seq: 2, active: []}, finishedGroup);
      stopButton = stopIconButton();
      assert.equal(stopButton.getAttribute('data-wait-messages'), 'false');
      assert.deepEqual(openedBoxes, [{callId: 'c_async', msg: 'Checking tests', release: undefined}]);
      await React.act(() => {
        stopButton.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.deepEqual(openedBoxes.at(-1), {
        callId: 'c_async',
        msg: undefined,
        release: {
          reason: 'user_released_wait',
          message: 'search omniroute',
          elapsedMs: 28557,
          remainingMs: 271442,
        },
      });

      // A result with the structured record and no `conversation:` line (a v2 result) reads
      // the same; when both exist the structured record wins.
      const structured = {
        reason: 'user_released_wait',
        message: 'from the field',
        elapsedMs: 10,
        remainingMs: 20,
      };
      const finishedWith = (output, conversation) => ({
        type: 'tools',
        items: [
          finishedGroup.items[0],
          {
            index: 1,
            part: {
              type: 'tool_result',
              callId: 'c_async',
              status: 'success',
              output,
              ...(conversation === undefined ? {} : {conversation}),
            },
          },
        ],
      });
      const idle = {turn_id: 't1', seq: 3, active: []};
      await renderGroup(idle, finishedWith('stopped: User stopped this async wait', structured));
      await React.act(() => {
        stopIconButton().dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.deepEqual(openedBoxes.at(-1), {callId: 'c_async', msg: undefined, release: structured});
      const both = finishedGroup.items[1].part.output;
      await renderGroup(idle, finishedWith(both, structured));
      await React.act(() => {
        stopIconButton().dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.deepEqual(openedBoxes.at(-1), {callId: 'c_async', msg: undefined, release: structured});
      const openedBefore = openedBoxes.length;
      // Neither a record nor a line: no control, as before.
      await renderGroup(idle, finishedWith('stopped: nothing to say'));
      assert.equal(document.querySelectorAll('button').length, 0);
      assert.equal(openedBoxes.length, openedBefore);

      // A wait with no messages yet: the same icon, unmarked, and it still opens the panel.
      await renderGroup({
        ...waitControls,
        active: waitControls.active.map(entry => ({...entry, messages: undefined})),
        call_messages: undefined,
      }, silentGroup);
      stopButton = stopIconButton();
      assert.equal(stopButton.getAttribute('aria-label'), 'Stop this wait and send a message (background work keeps running)');
      assert.equal(stopButton.getAttribute('data-wait-messages'), 'false');
      await React.act(() => {
        stopButton.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.deepEqual(openedBoxes.at(-1), {callId: 'c_async', msg: undefined, release: undefined});

      // Bug 3: a multi-tool group [read, async] stays open only while the wait can still be stopped.
      const toggleButton = () => document.querySelector('[aria-controls]');
      await renderGroup(waitControls);
      assert.equal(toggleButton().getAttribute('aria-expanded'), 'true', 'a stoppable wait holds the group open');
      const finishedMulti = (asyncArguments, result) => ({
        type: 'tools',
        items: [
          ...groupWith(asyncArguments).items,
          ...(result === undefined ? [] : [{index: 3, part: result}]),
        ],
      });
      const finishedResult = {
        type: 'tool_result',
        callId: 'c_async',
        status: 'success',
        output: finishedGroup.items[1].part.output,
      };
      const persistedCases = {
        'persisted arguments.messages': finishedMulti({action: 'wait', wait_ms: 60000, messages: 'Checking tests'}),
        'release record': finishedMulti({action: 'wait', wait_ms: 60000}, finishedResult),
      };
      for (const [label, persisted] of Object.entries(persistedCases)) {
        await renderGroup({turn_id: 't1', seq: 9, active: [], call_messages: {c_async: 'Checking tests'}}, persisted);
        assert.equal(toggleButton().getAttribute('aria-expanded'), 'false', `${label}: a finished async call leaves the group collapsed`);
        assert.equal(document.querySelectorAll('button').length, 0, `${label}: nothing listed while collapsed`);
        await React.act(() => {
          toggleButton().dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
        });
        assert.equal(toggleButton().getAttribute('aria-expanded'), 'true', `${label}: toggles open`);
        assert.equal(stopIconButton().getAttribute('aria-label') !== null, true, `${label}: stop/messages icon shows when expanded`);
        await React.act(() => {
          toggleButton().dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
        });
        assert.equal(toggleButton().getAttribute('aria-expanded'), 'false', `${label}: toggles closed`);
      }
      // A non-first async `stop` call collapses cleanly too.
      await renderGroup(idle, {
        type: 'tools',
        items: [
          {index: 0, part: {type: 'tool_call', callId: 'c_read', name: 'read', arguments: '{}'}},
          {index: 1, part: {type: 'tool_call', callId: 'c_stop', name: 'async', partial: false, arguments: JSON.stringify({action: 'stop', ids: ['x']})}},
          {index: 2, part: {type: 'tool_result', callId: 'c_stop', status: 'success', output: 'stopped'}},
        ],
      });
      assert.equal(toggleButton().getAttribute('aria-expanded'), 'false');

      // Outside WaitControlsContext (e.g. SubagentTranscript), the control does not render.
      await React.act(() =>
        root.render(
          React.createElement(WebUiActivityGroup, {
            group,
            scope: 'subagent',
            rowWidthPx: 600,
            isStreaming: false,
          }),
        ),
      );
      assert.equal(document.querySelectorAll('button').length, 0);
    });
  } finally {
    rmSync(scratch, {recursive: true, force: true});
  }
});

test('TranscriptParts wait-control gates are not limited to the async tool', () => {
  const partsSrc = readFileSync(new URL('./components/TranscriptParts.tsx', import.meta.url), 'utf8');
  const activityGroupSrc = partsSrc.slice(
    partsSrc.indexOf('function WebUiActivityGroup('),
    partsSrc.indexOf('export function WebUiParts('),
  );
  // Any tool's active can_stop wait holds the group open; messages resolve for every call.
  assert.equal(activityGroupSrc.includes("call.name !== 'async'"), false);
  assert.equal(activityGroupSrc.includes("call.name === 'async'"), false);
  assert.ok(activityGroupSrc.includes('for (const {call} of groupCalls) {'));
  assert.ok(activityGroupSrc.includes('findActiveWaitForCall(call.callId, waitControl.waitControls)?.can_stop === true'));
  assert.ok(activityGroupSrc.includes('const callMessages = resolveAsyncCallMessages(call, waitControl?.waitControls);'));
  // The conversation button still comes from the result's record, whatever the tool.
  assert.ok(activityGroupSrc.includes('release?.message !== undefined'));
});
