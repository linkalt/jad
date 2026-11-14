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

test('WaitMessagesDrawer always keeps input editable across active wait, running steer, and finished follow-up modes', async () => {
  const {transformWithOxc} = await import('vite');
  const scratch = new URL('../node_modules/.cache/wait-drawer-ui-test/', import.meta.url);
  mkdirSync(scratch, {recursive: true});
  try {
    const drawerSrc = readFileSync(new URL('./components/WaitMessagesDrawer.tsx', import.meta.url), 'utf8')
      .replace("from '../wait-controls'", `from ${JSON.stringify(new URL('./wait-controls.ts', import.meta.url).href)}`)
      .replace("from '../api'", `from ${JSON.stringify(new URL('./api.ts', import.meta.url).href)}`).replace("import * as stylex from '@stylexjs/stylex';", 'const stylex = {create: obj => obj};');
    const compiled = await transformWithOxc(drawerSrc, 'WaitMessagesDrawer.tsx', {jsx: {runtime: 'automatic'}});
    writeFileSync(new URL('WaitMessagesDrawer.mjs', scratch), compiled.code);

    await withDom(async ({dom, React, root}) => {
      const {WaitMessagesDrawer} = await import(new URL('WaitMessagesDrawer.mjs', scratch).href);

      const closedCalls = [];
      const submitCalls = [];
      const steerCalls = [];
      const followUpCalls = [];
      const activeWait = {
        wait_id: 'w_1',
        call_id: 'call_1',
        effective_wait_ms: 60000,
        started_at: new Date(Date.now() - 5000).toISOString(),
        deadline_at: new Date(Date.now() + 45000).toISOString(),
        can_stop: true,
        messages: 'Still compiling step 2',
      };

      const render = (props) =>
        React.act(() =>
          root.render(React.createElement(WaitMessagesDrawer, props)),
        );

      // Mode 1: Active stoppable wait with empty draft -> "Stop wait" + "Keep waiting".
      await render({
        box: {
          isOpen: true,
          callId: 'call_1',
          waitId: 'w_1',
          selectedMessages: 'Still compiling step 2',
          draft: '',
          isSubmitting: false,
          error: null,
          seenReplySeq: 1,
          thread: [],
        },
        activeWait,
        isRunning: true,
        callMessages: 'Still compiling step 2',
        maxMessageBytes: 8192,
        deadlineTickMs: 1000,
        onChangeDraft: () => {},
        onSubmitRelease: id => submitCalls.push(id),
        onSubmitSteer: () => steerCalls.push(true),
        onSubmitFollowUp: () => followUpCalls.push(true),
        onClose: () => closedCalls.push(true),
      });

      const bodyText = document.body.textContent;
      assert.match(bodyText, /Still compiling step 2/);
      assert.match(bodyText, /Background handles will keep running/);
      assert.match(bodyText, /Stop wait/);
      assert.match(bodyText, /Keep waiting/);

      const keepWaiting = [...document.querySelectorAll('button')].find(b => b.textContent.includes('Keep waiting'));
      assert.ok(keepWaiting);
      await React.act(() => {
        keepWaiting.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.equal(closedCalls.length, 1);
      assert.equal(submitCalls.length, 0);

      // Mode 1 with draft text -> "Send & stop wait" triggers release.
      await render({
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
        },
        activeWait,
        isRunning: true,
        callMessages: 'Still compiling step 2',
        maxMessageBytes: 8192,
        deadlineTickMs: 1000,
        onChangeDraft: () => {},
        onSubmitRelease: id => submitCalls.push(id),
        onSubmitSteer: () => steerCalls.push(true),
        onSubmitFollowUp: () => followUpCalls.push(true),
        onClose: () => closedCalls.push(true),
      });
      const sendBtn = [...document.querySelectorAll('button')].find(b => b.textContent.includes('Send & stop wait'));
      assert.ok(sendBtn);
      await React.act(() => {
        sendBtn.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.deepEqual(submitCalls, ['w_1']);

      // Mode 2: Run active, no stoppable wait right now -> editable input + "Send" triggers steer.
      await render({
        box: {
          isOpen: true,
          callId: 'call_1',
          selectedMessages: 'Still compiling step 2',
          draft: 'Steer question',
          isSubmitting: false,
          error: null,
          seenReplySeq: 1,
          thread: [{id: 'u1', role: 'user', text: 'ETA?'}],
        },
        activeWait: undefined,
        isRunning: true,
        callMessages: 'Still compiling step 2',
        maxMessageBytes: 8192,
        deadlineTickMs: 1000,
        onChangeDraft: () => {},
        onSubmitRelease: id => submitCalls.push(id),
        onSubmitSteer: () => steerCalls.push(true),
        onSubmitFollowUp: () => followUpCalls.push(true),
        onClose: () => closedCalls.push(true),
      });
      assert.match(document.body.textContent, /Run active/);
      const steerTextarea = document.querySelector('textarea');
      assert.ok(steerTextarea);
      assert.equal(steerTextarea.readOnly, false);
      assert.equal(steerTextarea.disabled, false);
      const steerSendBtn = [...document.querySelectorAll('button')].find(b => b.textContent.trim() === 'Send');
      assert.ok(steerSendBtn);
      assert.equal(steerSendBtn.disabled, false);
      await React.act(() => {
        steerSendBtn.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.equal(steerCalls.length, 1);
      assert.equal(followUpCalls.length, 0);

      // Mode 3: Wait & run finished -> input stays editable (never readOnly), "Send" triggers follow-up turn.
      await render({
        box: {
          isOpen: true,
          callId: 'call_1',
          selectedMessages: 'Still compiling step 2',
          draft: 'Follow-up turn',
          isSubmitting: false,
          error: 'the async wait has already finished',
          seenReplySeq: 1,
          thread: [],
        },
        activeWait: undefined,
        isRunning: false,
        callMessages: 'Still compiling step 2',
        maxMessageBytes: 8192,
        deadlineTickMs: 1000,
        onChangeDraft: () => {},
        onSubmitRelease: id => submitCalls.push(id),
        onSubmitSteer: () => steerCalls.push(true),
        onSubmitFollowUp: () => followUpCalls.push(true),
        onClose: () => closedCalls.push(true),
      });
      assert.match(document.body.textContent, /Wait finished/);
      assert.match(document.body.textContent, /the async wait has already finished/);
      const textarea = document.querySelector('textarea');
      assert.ok(textarea);
      assert.equal(textarea.value, 'Follow-up turn');
      assert.equal(textarea.readOnly, false);
      assert.equal(textarea.disabled, false);
      const followUpSendBtn = [...document.querySelectorAll('button')].find(b => b.textContent.trim() === 'Send');
      assert.ok(followUpSendBtn);
      assert.equal(followUpSendBtn.disabled, false);
      await React.act(() => {
        followUpSendBtn.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.equal(followUpCalls.length, 1);

      // Empty draft disables "Send" when no active wait is present.
      await render({
        box: {
          isOpen: true,
          callId: 'call_1',
          selectedMessages: 'Still compiling step 2',
          draft: '   ',
          isSubmitting: false,
          error: null,
          seenReplySeq: 1,
          thread: [],
        },
        activeWait: undefined,
        isRunning: false,
        callMessages: 'Still compiling step 2',
        maxMessageBytes: 8192,
        deadlineTickMs: 1000,
        onChangeDraft: () => {},
        onSubmitRelease: id => submitCalls.push(id),
        onSubmitSteer: () => steerCalls.push(true),
        onSubmitFollowUp: () => followUpCalls.push(true),
        onClose: () => closedCalls.push(true),
      });
      const disabledSendBtn = [...document.querySelectorAll('button')].find(b => b.textContent.trim() === 'Send');
      assert.ok(disabledSendBtn);
      assert.equal(disabledSendBtn.disabled || disabledSendBtn.getAttribute('aria-disabled') === 'true', true);
      const beforeClick = followUpCalls.length;
      await React.act(() => {
        disabledSendBtn.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.equal(followUpCalls.length, beforeClick);
    });
  } finally {
    rmSync(scratch, {recursive: true, force: true});
  }
});

test('TranscriptParts async row exposes Stop and you have messages only inside WaitControlsContext and auto-expands ToolGroupRow', async () => {
  const {transformWithOxc} = await import('vite');
  const scratch = new URL('../node_modules/.cache/wait-parts-ui-test/', import.meta.url);
  mkdirSync(scratch, {recursive: true});
  try {
    const partsSrc = readFileSync(new URL('./components/TranscriptParts.tsx', import.meta.url), 'utf8');
    // Rewrite relative imports so Oxc-compiled module loads cleanly from cache dir.
    const rewritten = partsSrc
      .replaceAll("'../", JSON.stringify(new URL('./', import.meta.url).href) + '+ "')
      .replace(/from "([^"]+\/)"\+ "([^"]+)"/g, (_, base, rel) => `from ${JSON.stringify(new URL(rel + (rel.endsWith('.json') || rel.endsWith('.ts') || rel.endsWith('.tsx') ? '' : '.ts'), base).href)}`)
      .replace("from './activity-panel'", `from ${JSON.stringify(new URL('./components/activity-panel.ts', import.meta.url).href)}`)
      .replace("from './wait-controls-context'", `from ${JSON.stringify(new URL('./components/wait-controls-context.ts', import.meta.url).href)}`)
      .replace("from './CitationList'", `from ${JSON.stringify(new URL('./components/CitationList.tsx', import.meta.url).href)}`)
      .replace("from './MarkdownText'", `from ${JSON.stringify(new URL('./components/MarkdownText.tsx', import.meta.url).href)}`)
      .replace("from './StoredImages'", `from ${JSON.stringify(new URL('./components/StoredImages.tsx', import.meta.url).href)}`)
      .replace("from './scroll-position'", `from ${JSON.stringify(new URL('./components/scroll-position.ts', import.meta.url).href)}`);

    // Simpler: directly test the compiled WaitControlsContext + toolGroupLayout + TranscriptParts source contracts
    // and compile a minimal React harness with real @astryxdesign/core + real WaitControlsContext + real wait-controls.ts.
    const groupSrc = partsSrc.slice(
      partsSrc.indexOf('function ToolGroupRow('),
      partsSrc.indexOf('function WebUiActivityGroup('),
    );
    const activityGroupSrc = partsSrc.slice(
      partsSrc.indexOf('function WebUiActivityGroup('),
      partsSrc.indexOf('export function WebUiParts('),
    );
    assert.ok(groupSrc.includes('holdsWaitControl'));
    assert.ok(activityGroupSrc.includes('WaitControlsContext'));
    assert.ok(activityGroupSrc.includes('Stop this wait and send a message (background work keeps running)'));
    assert.ok(activityGroupSrc.includes('you have messages'));

    const harness = `
      import React, {Fragment, useContext, useId, useState} from 'react';
      import {Button, ChatToolCalls, HStack, Icon, StackItem, Text, VStack} from '@astryxdesign/core';
      import * as stylex from '@stylexjs/stylex';
      import {toolGroupLayout} from ${JSON.stringify(new URL('./tool-group.ts', import.meta.url).href)};
      import {findActiveWaitForCall, resolveAsyncCallMessages} from ${JSON.stringify(new URL('./wait-controls.ts', import.meta.url).href)};
      import {WaitControlsContext} from ${JSON.stringify(new URL('./components/wait-controls-context.ts', import.meta.url).href)};
      import {ActivityPanelContext} from ${JSON.stringify(new URL('./components/activity-panel.ts', import.meta.url).href)};
      const styles = {groupedActivity: {}, groupHeaderCall: {}, activityTrigger: {}, groupToggle: {}, activityGroup: {}, toolCallsFlush: {}};
      const toolCallStatus = r => r ? (r.status === 'error' ? 'error' : 'complete') : 'running';
      const toolCallItem = (call, result) => ({key: 'tool-' + call.callId, name: call.name, status: toolCallStatus(result)});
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
      const group = {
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
              arguments: JSON.stringify({action: 'wait', wait_ms: 60000, messages: 'Checking tests'}),
            },
          },
        ],
      };

      await React.act(() =>
        root.render(
          React.createElement(
            ActivityPanelContext.Provider,
              {value: {openKey: undefined, toggle: d => panelToggles.push(d.key), update: () => {}}},
              React.createElement(
                WaitControlsContext.Provider,
                {
                  value: {
                    waitControls: {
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
                    },
                    onOpenWaitBox: (callId, msg) => openedBoxes.push({callId, msg}),
                  },
                },
                React.createElement(WebUiActivityGroup, {
                  group,
                  scope: 'live',
                  rowWidthPx: 600,
                  isStreaming: true,
                }),
              ),
            ),
          ),
        );

      // Listed async call is visible immediately (ToolGroupRow auto-expanded).
      const buttons = [...document.querySelectorAll('button')];
      const stopBtn = buttons.find(b => b.textContent === 'Stop');
      const msgBtn = buttons.find(b => b.textContent === 'you have messages');
      assert.ok(stopBtn, 'Stop button renders inside ToolGroupRow');
      assert.equal(stopBtn.getAttribute('aria-label'), 'Stop this wait and send a message (background work keeps running)');
      assert.ok(msgBtn, 'you have messages button renders');

      await React.act(() => {
        stopBtn.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      await React.act(() => {
        msgBtn.dispatchEvent(new dom.window.MouseEvent('click', {bubbles: true}));
      });
      assert.equal(openedBoxes.length, 2);
      assert.deepEqual(openedBoxes[0], {callId: 'c_async', msg: 'Checking tests'});
      assert.equal(panelToggles.length, 0, 'clicking Stop or you have messages never toggles ActivityPanel');

      // Outside WaitControlsContext (e.g. SubagentTranscript), neither button renders.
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
