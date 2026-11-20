// Test-only: loads the production TranscriptRow through Vite SSR and renders it to plain text.
import React from 'react';
import {renderToStaticMarkup} from 'react-dom/server';

// ViewPane's only import of the title helper is replaced by a wrapper that records the input the pane
// really passes and returns the real result, so the title wiring is observed instead of re-implemented.
const SPY_ID = '\0pane-title-spy';
const paneTitleSpy = {
  name: 'pane-title-spy',
  enforce: 'pre',
  resolveId: (id, importer) => (id === '../pane-title' && importer?.endsWith('/components/ViewPane.tsx') ? SPY_ID : undefined),
  load: id => id === SPY_ID
    ? `import {paneTitleParts as real} from '/src/pane-title.ts';
       export const paneTitleParts = input => { (globalThis.__paneTitleInputs ??= []).push(input); return real(input); };`
    : undefined,
};

export async function loadTranscriptRowRenderer() {
  const {createServer} = await import('vite');
  const server = await createServer({
    root: new URL('..', import.meta.url).pathname,
    server: {middlewareMode: true},
    appType: 'custom',
    logLevel: 'error',
    plugins: [paneTitleSpy],
  });
  const module = await server.ssrLoadModule('/src/components/TranscriptRow.tsx');
  const assistant = await server.ssrLoadModule('/src/components/AssistantMessage.tsx');
  const {ViewPane} = await server.ssrLoadModule('/src/components/ViewPane.tsx');
  const toText = html => html.replace(/<style[\s\S]*?<\/style>/g, '').replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ');
  const renderText = element => {
    globalThis.window = {localStorage: {getItem: () => null, setItem() {}, removeItem() {}}};
    return toText(renderToStaticMarkup(element));
  };
  const noop = () => {};
  // The real ViewPane for one view: `rows` is what App's render merge hands it (canonical rows plus overlays);
  // `overrides` set any other pane prop, for example the pane's current next-run selection.
  const renderPane = (viewKey, rows, overrides = {}) => renderText(React.createElement(ViewPane, {
    viewKey,
    label: 'chat',
    session: undefined,
    profile: undefined,
    isLive: true,
    isRunning: false,
    isStreaming: false,
    pendingDraft: false,
    provider: undefined,
    model: undefined,
    effortLabel: undefined,
    hasLiveAttachedRun: false,
    isFocused: true,
    isReadmeShown: false,
    isDivided: false,
    composerSessionId: 's1',
    onSubmitComposer: () => false,
    onStopComposer: noop,
    isComposerDisabled: false,
    placeholder: '',
    defaultPanel: null,
    panelStorageId: 'primary-label',
    isPanelAtWindowEdge: false,
    onUsePrompt: noop,
    onUseTemplate: noop,
    onUseSkill: noop,
    onRegisterComposerInsert: noop,
    slashCommands: undefined,
    onSlashCommand: noop,
    onSlashError: noop,
    onComposerError: noop,
    showHeader: false,
    threads: {[viewKey]: rows},
    pendingInputs: {},
    historyBlocks: {},
    failures: undefined,
    assistantPresentation: undefined,
    reconnect: undefined,
    retry: undefined,
    page: undefined,
    isFrontCompactionSelectionMode: false,
    isFrontCompactionConfirmationOpen: false,
    frontCompactionTargetMessageId: undefined,
    onSelectFrontCompaction: undefined,
    onLoadFull: noop,
    onLoadOlderTurns: noop,
    onFocus: noop,
    onClose: undefined,
    ...overrides,
  }));
  return {
    ...module,
    renderPane,
    /** The inputs the rendered panes passed to the title helper since the last call. */
    takePaneTitleInputs() {
      const inputs = globalThis.__paneTitleInputs ?? [];
      globalThis.__paneTitleInputs = [];
      return inputs;
    },
    AssistantIdentity: assistant.AssistantIdentity,
    renderText,
    renderRow: (message, assistantAttribution) =>
      renderText(React.createElement(module.TranscriptRow, {message, assistantAttribution})),
    async close() {
      delete globalThis.window;
      delete globalThis.__paneTitleInputs;
      await server.close();
    },
  };
}
