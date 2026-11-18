// Test-only: loads the production TranscriptRow through Vite SSR and renders it to plain text.
import React from 'react';
import {renderToStaticMarkup} from 'react-dom/server';

export async function loadTranscriptRowRenderer() {
  const {createServer} = await import('vite');
  const server = await createServer({
    root: new URL('..', import.meta.url).pathname,
    server: {middlewareMode: true},
    appType: 'custom',
    logLevel: 'error',
  });
  const module = await server.ssrLoadModule('/src/components/TranscriptRow.tsx');
  const assistant = await server.ssrLoadModule('/src/components/AssistantMessage.tsx');
  const toText = html => html.replace(/<style[\s\S]*?<\/style>/g, '').replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ');
  const renderText = element => {
    globalThis.window = {localStorage: {getItem: () => null, setItem() {}, removeItem() {}}};
    return toText(renderToStaticMarkup(element));
  };
  return {
    ...module,
    AssistantIdentity: assistant.AssistantIdentity,
    renderText,
    renderRow: message => renderText(React.createElement(module.TranscriptRow, {message})),
    renderRows: messages => messages.map(message => renderText(React.createElement(module.TranscriptRow, {message}))),
    async close() {
      delete globalThis.window;
      await server.close();
    },
  };
}
