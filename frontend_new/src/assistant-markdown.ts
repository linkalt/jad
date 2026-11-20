/**
 * @input Assistant Markdown text, possibly a standalone JSON object or array.
 * @output The same text, or the JSON pretty-printed inside a `json` fenced code block.
 * @pos Presentation helper applied where assistant text is rendered; copy payloads keep the raw text.
 */

const MIN_FENCE_LENGTH = 3;

function longestBacktickRun(text: string): number {
  let longest = 0;
  for (const run of text.match(/`+/g) ?? []) {
    longest = Math.max(longest, run.length);
  }
  return longest;
}

/**
 * Wraps a text that is entirely a JSON object or array in a `json` code fence.
 * Prose, primitives, already-fenced Markdown, and invalid or partial JSON
 * (a stream still arriving) are returned unchanged.
 */
export function formatAssistantMarkdown(text: string): string {
  const trimmed = text.trim();
  if (!trimmed.startsWith('{') && !trimmed.startsWith('[')) {
    return text;
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    return text;
  }
  if (parsed === null || typeof parsed !== 'object') {
    return text;
  }
  const body = JSON.stringify(parsed, null, 2);
  const fence = '`'.repeat(Math.max(MIN_FENCE_LENGTH, longestBacktickRun(body) + 1));
  return `${fence}json\n${body}\n${fence}`;
}
