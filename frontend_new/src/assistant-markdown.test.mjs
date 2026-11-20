import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {test} from 'node:test';

import {formatAssistantMarkdown} from './assistant-markdown.ts';

test('a JSON object is pretty-printed in a json fence', () => {
  assert.equal(
    formatAssistantMarkdown('{"a":1,"b":[true,null]}'),
    '```json\n{\n  "a": 1,\n  "b": [\n    true,\n    null\n  ]\n}\n```',
  );
});

test('a JSON array with surrounding whitespace is fenced', () => {
  assert.equal(formatAssistantMarkdown('\n [1, 2] \n'), '```json\n[\n  1,\n  2\n]\n```');
});

test('backticks inside JSON strings lengthen the fence', () => {
  const out = formatAssistantMarkdown(JSON.stringify({code: 'a ``` b'}));
  assert.ok(out.startsWith('````json\n'));
  assert.ok(out.endsWith('\n````'));
});

test('primitives, prose, links, and fenced blocks are untouched', () => {
  for (const text of [
    '42',
    '"text"',
    'null',
    'true',
    'hello {"a":1}',
    '[x](https://example.com)',
    '[note] this is prose',
    '{not json}',
    '```json\n{"a":1}\n```',
    '# Heading',
    '',
  ]) {
    assert.equal(formatAssistantMarkdown(text), text);
  }
});

test('partial JSON while streaming is untouched', () => {
  for (const text of ['{"a":', '[1, 2', '{"a":{"b":1}']) {
    assert.equal(formatAssistantMarkdown(text), text);
  }
});

test('assistant render sites use the formatter and the copy payload does not', () => {
  const parts = readFileSync(new URL('./components/TranscriptParts.tsx', import.meta.url), 'utf8');
  const message = readFileSync(new URL('./components/AssistantMessage.tsx', import.meta.url), 'utf8');
  const readOnly = readFileSync(new URL('./components/ReadOnlyTranscript.tsx', import.meta.url), 'utf8');
  assert.match(parts, /formatAssistantMarkdown\(contentPart\.text\)/);
  assert.match(message, /formatAssistantMarkdown\(message\.text\)/);
  assert.match(readOnly, /formatAssistantMarkdown\(part\.text\)/);
  assert.doesNotMatch(message, /assistantOutputMarkdown[\s\S]{0,200}formatAssistantMarkdown/);
});
