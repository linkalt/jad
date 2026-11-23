# anthropic adapter

Serves the OpenAI **Responses API** (`POST /v1/responses`, streaming and not) on top of the **Anthropic Messages API**. jad runs it in its own process when a model file says `"api": "anthropic_messages"`: nothing to start. The settings below go in the model file's `anthropic` object (`sample/schemes/models/model.schema.json`, `sample/jad/models/cheap/haiku.json`), except `listen`, `caller_token_env` and `upstream.base_url`, which are refused there: nothing listens, and the upstream is the model file's `base_url`. See "Other provider protocols" in `backend-go/README.md`.

**The standalone `anthropic-adapter` command was removed** (T-014, `backend-go/DECISIONS.md`). It served this translation on a TCP port for other clients; a model file that pointed `base_url` at it must switch to `"api": "anthropic_messages"` with the real Anthropic `base_url` (or leave `base_url` out), and a config file of that command becomes the model file's `anthropic` object without `listen`, `caller_token_env` and `upstream.base_url`. The text below was written for the command and keeps its description of the translation, the limits and the credential findings.

```
jad run  --Responses-->  in-process adapter  --Messages-->  api.anthropic.com
```

## Passing the caller's token

By default the adapter passes the caller's token through (the backend sends the token from `api_key_env`) and forwards it upstream as `Authorization: Bearer ...`, the form Anthropic documents. `upstream.auth_header: "x-api-key"` sends the legacy header instead, for a proxy that expects it. A request with neither header gets 401 and never reaches Anthropic.

**Credentials.** By default the adapter passes the token through and does not know what kind it is, so an API key (`sk-ant-api...`) and a short-lived Workload Identity Federation access token both work. Getting and refreshing a WIF token is a job for a separate tool: put the current token in the environment variable named by `api_key_env`.

**Claude subscription (Pro, Max, Team, Enterprise) sign-in was removed.** `upstream.credential_file`, `upstream.expiry_margin_ms` (which only applied to it) and the `claude-auth` command no longer exist. A model file that sets either key is refused with an error that says so and to use an API key; the request is never sent with some other credential. A credential file written earlier is left on disk, unread. The findings below are kept because they explain why, and why `system_prefix` is discouraged.

Anthropic's Claude Code legal page (code.claude.com/docs/en/legal-and-compliance, read 2026-10-08) limits subscription credentials to ordinary use of Claude Code and other native Anthropic applications, and says developers may not collect, store or intermediate Claude.ai credentials. The Messages API authentication page documents API keys, Workload Identity Federation and App Attest only. Whether your own account in your own tool is allowed is not settled by those pages; the risk to the account is the account owner's. **What happened on 2026-10-08 with one Pro/Max-type account (a subscription, not a Console account):**

1. With the bearer token and no system prompt, Anthropic answered `429 rate_limit_error` with the body `"Error"`, `x-should-retry: true`, and no `retry-after` or `anthropic-ratelimit-*` header. Adding `anthropic-beta: claude-code-20250219,oauth-2025-04-20`, `x-app: cli` and a `claude-cli/…` user agent (`upstream.beta`, `upstream.extra_headers`) changed nothing.
2. Three small requests (`Say OK`, no tools) through the adapter: `claude-haiku-5-5` without a system prompt, 429; `claude-haiku-5-5` and `claude-sonnet-5-5` with the system prompt `You are Claude Code, Anthropic's official CLI for Claude.`, 200.
3. A real session turn with `upstream.system_prefix` set to that sentence was then refused with **`400 invalid_request_error`: "Third-party apps now draw from your extra usage, not your plan limits. Add more at claude.ai/settings/usage and keep going."**, with the header `anthropic-ratelimit-unified-overage-disabled-reason: org_level_disabled` and `x-should-retry: false`.

So Anthropic recognises this traffic as a third-party app and bills it as **extra usage, not the plan**. When extra usage is off for the organization, the request is refused. The Claude Code sentence got past the earlier 429 gate but does not avoid this one, and nothing here tries to. Probes 1 and 2 were three tiny requests that returned 200; the later turn had tools, long instructions, thinking and cache markers, and which part led to the 400 is **not known**. The beta header, `x-app` and the user agent were on in every request; they were not removed one at a time. The user-agent value `claude-cli/2.1.287 (external, cli)` is a guess at the format. Tool-name renaming (pi's "stealth mode") is not built.

**`upstream.system_prefix` is documented but discouraged.** It sends the text you give as the first system block. With the Claude Code sentence from probe 2 it makes the request claim to be Claude Code, which the program is not. It is off by default. It does not make the plan pay for the request, and the one outcome measured with it is the refusal above. Use it only if you knowingly want that, and expect your account's terms to apply. **If you want Claude in this harness, use an API key** (console.anthropic.com): set the variable named by `api_key_env` to the key and leave `system_prefix`, `beta` and `extra_headers` out. That is the documented route, and the adapter needs no other setting for it.

## Configuration

Schema: `sample/schemes/models/anthropic-adapter.schema.json`. A standalone-format test fixture with the per-model table: `testdata/adapter.json`. Unknown keys are rejected, so a misspelled key cannot fall back to a default silently. Every key below is optional.

| Key | Default | Meaning |
| --- | --- | --- |
| `upstream.base_url` | `https://api.anthropic.com` | `/v1/messages` is appended. |
| `upstream.anthropic_version` | `2023-06-01` | `anthropic-version` header. |
| `upstream.auth_header` | `bearer` | `bearer` sends `Authorization: Bearer <token>`; `x-api-key` sends the legacy header. |
| `upstream.beta` | `[]` | Joined into `anthropic-beta`. For a `budget` profile with tool loops that should think between calls (Opus 4.5, Sonnet 4.5 and earlier Claude 4 models), add `interleaved-thinking-2025-05-14`; Haiku 4.5 ignores it, and Opus 4.6 has no interleaving in manual mode (use `adaptive`). |
| `upstream.system_prefix` | `""` | Sent as the first system block of every request, as a block of its own, before the caller's instructions. Empty sends nothing extra. **Discouraged** when it says the request is from another application: with the Claude Code sentence it claims an identity the program does not have, and it does not avoid the third-party billing refusal described in the credentials section. |
| `upstream.extra_headers` | `{}` | Headers added to every upstream request. `authorization`, `x-api-key`, `anthropic-version`, `anthropic-beta`, `content-type`, `content-length` and `host` are refused here: they come from other keys. |
| `upstream.request_timeout_ms` | `600000` | Deadline of one upstream request, the whole stream included. |
| `upstream.max_event_bytes` | `16777216` | Largest single upstream stream event. A larger one ends the stream with an error. |
| `upstream.stream_retry.max_retries` | `0` | Retries of a stream whose first event is an error. `0` is off. |
| `upstream.stream_retry.delay_ms` | `1000` | Wait before each retry. |
| `upstream.stream_retry.error_types` | `overloaded_error`, `api_error` | Error types that are retried. |
| `default_max_tokens` | `8192` | Sent when the request has no `max_output_tokens` (Anthropic requires it). |
| `max_request_bytes` | `67108864` | Largest accepted body. |
| `log.upstream_errors` | `true` | One line on stderr per failed upstream call: an HTTP error status, an error event in a stream, a non-stream body for a stream request, or an error body behind HTTP 200. Success is not logged. |
| `log.body_bytes` | `2048` | How much of the response body (or error message) is logged, on one line. `0` logs none. |
| `log.headers` | `request-id`, `retry-after`, `x-should-retry`, `anthropic-ratelimit-*`, `content-type`, `server`, `cf-ray` | Response header names to log; matched without regard to case; a trailing `*` is a prefix. The line also lists the **names** of the request headers the adapter sent (`sent_header_names`), never their values, so the credential cannot reach the log. |
| `strip_schema_keywords` | `oneOf`, `allOf`, `anyOf` | Removed from the **top level** of every tool's `input_schema`, because Anthropic answers 400 `input_schema does not support oneOf, allOf, or anyOf at the top level`. The harness's `fetch`, `task`, `memory` and `process` tools use them. Nested schemas are not touched, and a schema with none of them is sent byte for byte. The caller still validates each call against its full schema; the model no longer sees the "one of these fields is required" rule. Each removal is listed in `X-Adapter-Ignored-Fields` as `tools.<name>.<keyword>`. `[]` sends schemas unchanged. |
| `unsupported_fields` | `ignore` | `ignore` drops a field with no Anthropic equivalent and lists it in the `X-Adapter-Ignored-Fields` response header; `reject` answers 400. |
| `synthesize_missing_tool_results` | `true` | Answers a `function_call` that has no output with an error `tool_result`. |
| `default_profile`, `models[]` | thinking `none` | Per-model rules, see below. |

### Model profiles

Which thinking parameters a Claude model accepts differs per model, and changes with releases, so it is data. `models` is a list; the **first** entry whose `match` regular expression fits the request's `model` wins, otherwise `default_profile` applies. Put the more specific pattern first.

| Key | Meaning |
| --- | --- |
| `thinking` | `none` sends no thinking parameter. `adaptive` sends `thinking: {type: adaptive}` and `output_config.effort`. `budget` sends `thinking: {type: enabled, budget_tokens}` for models that still need it. |
| `display` | `thinking.display` to send: `summarized`, `omitted` or empty. Many current models default to `omitted`, which returns the signature without any text. |
| `default_effort` | Used when the request has no `reasoning.effort`. `none` turns thinking off. |
| (thinking `disabled`) | `thinking: "disabled"` in a profile sends `thinking: {type: disabled}`; a request `reasoning.effort` of `none` does the same. Adaptive thinking is skipped when `tool_choice` forces a tool (`required` or a named function). `temperature` and `top_p` outside `[0, 1]` are refused with 400. `extra_body.top_k` is omitted while thinking is on and under `fixed_sampling`. |
| `effort_map` | Responses effort to `output_config.effort`. Missing keys use the defaults. |
| `effort_budget` | Responses effort to `budget_tokens` in `budget` mode. Missing keys use the defaults. |
| `mid_conversation_system` | Send later system and developer messages as `role: system` instead of folding them into a user message. |
| `fixed_sampling` | The model rejects non-default `temperature`, `top_p` and `top_k` on every request, thinking or not (and `temperature` together with `top_p`). When `true`, `temperature` and `top_p` are omitted and listed in `X-Adapter-Ignored-Fields`. Default `false`. The sample sets it for Sonnet 5, the 5.x families and Opus 4.8. Opus 4.7 is on the documentation's list too, but the sample has no separate profile for it (it shares the 4.6 one), so set it there yourself if you use it. |
| `structured_output` | `native` (default) sends a `text.format` of type `json_schema` as `output_config.format` `{"type":"json_schema","schema":...}`; `name`, `description` and `strict` have no Anthropic equivalent and are dropped (the schema is always enforced). `unsupported` is for models without structured outputs: the `text` field then goes through `unsupported_fields`. The sample sets `unsupported` on `default_profile`, which serves model names no profile matches. |
| `extra_body` | Top-level fields merged last into the `/v1/messages` body of requests this profile serves (`models[]` entry or `default_profile`; no global one, since models differ in what they accept). Values are sent as written (an object's keys are sorted). An object under a name the adapter also sends (`metadata`) is merged key by key: `extra_body` wins on a shared key, the adapter's other keys stay, scalars and arrays replace, and `null` removes the key at any depth. Examples: `metadata`, `top_k`, `stop_sequences`, `service_tier`, `cache_control` `{"type":"ephemeral","ttl":"1h"}`. Fields the adapter builds from the client request are refused at load. In a jad model file a `cache_control` here is accepted only with `"cache_profile": "disabled"`, because any other cache profile sets the cache markers itself (see Prompt caching). Default `{}`. |

`testdata/adapter.json` encodes the per-model table as read from the Anthropic documentation on the day it was written. A test checks that it loads, validates against the schema, and gives each family the profile it names, but **the table itself has not been checked against the live API**. Check it against the current documentation before relying on it.

### Prompt caching

The adapter has no cache keys of its own. Since T-041 the markers come from the cache manager (`internal/promptcache`): the model file's `cache_profile` (built-in `disabled` by default when omitted, opt-in `standard`, or a file in `catalogs.cache`; see `sample/schemes/models/cache-profile.schema.json`) is turned into a plan that the runner puts on the request context, and the adapter places the markers the plan names. `anthropic.cache` was removed: a model file that still has it fails to load with the migration text, and `ParseEmbeddedConfig` no longer turns caching on by default. A request without a plan (the adapter used directly, or `cache_profile: disabled`) carries no marker.

A cache write costs 1.25x (5 minutes) or 2x (1 hour) the input price, so caching pays only when the same prefix is reused within the TTL. Anthropic allows four breakpoints per request.

- **`standard`** sends the top-level `cache_control`, which marks the last cacheable block of the request. The agent backends append changing state context at the end of every request, so that breakpoint can land on text that differs on every request and never hit. Use an `advanced` profile for these backends.
- **`advanced`** (`provider: anthropic`) places up to four breakpoints, each with its own TTL (`5m` or `1h`): `system` marks the last system block (the cached prefix then covers the tools too; the last tool when there is no system block), `compaction_cache` the end of the compacted history, `last_turn` the end of the newest finished turn and `last_step` the newest finished step of the running turn. Only blocks that come from a real conversation item carry a marker, so system or developer text that follows the conversation is skipped. Two breakpoints that land on one block share one marker with the longer TTL. `sample/jad/cache/anthropic-5m.json` is a profile for `sample/jad/models/cheap/haiku.json`.
- **`disabled`** sends no marker.

## What is translated

- **Input.** User, assistant, system and developer messages. `input_text`, `input_image` (data URL or `https` URL) and `input_file` (PDF or text as `file_data`, or `file_url`). `function_call` becomes `tool_use` and `function_call_output` becomes `tool_result`. Every result goes into the one user message right after its call, results first. Leading system text goes to the top-level `system`.
- **Reasoning.** Anthropic's `thinking` and `redacted_thinking` blocks, signature included, travel JSON-encoded in the Responses `reasoning` item's `encrypted_content`, and are decoded and sent back unchanged on the next request. Anthropic requires this when tools are used. A reasoning item the adapter did not produce, or a block without a signature, is dropped.
- **Tools.** `function` tools, `tool_choice` (`auto`, `required`, `none`, a named function) and `parallel_tool_calls: false`.
- **Output.** Text, function calls and reasoning, as streamed events (`response.output_item.added`, `output_text.delta`, `function_call_arguments.delta`, `reasoning_text.delta`, ..., `response.completed`) or as one response object. The terminal event carries the full `output` list, which the TypeScript backend rebuilds from.
- **Stop reasons.** `end_turn`, `tool_use` and `stop_sequence` complete. `max_tokens` gives `response.incomplete` (`max_output_tokens`); `model_context_window_exceeded`, `pause_turn` and `compaction` give `incomplete` with that same string as the reason; `refusal` gives `incomplete` (`content_filter`).
- **Usage.** Cache read and creation tokens are added into `input_tokens`, as the Responses API counts them, and reported in `input_tokens_details`. `output_tokens_details.thinking_tokens` is reported as `output_tokens_details.reasoning_tokens` (0 when omitted), in streams too. A stream that fails after usage arrived carries that usage on `response.failed`, so it is still billed.
- **Errors.** An HTTP error from Anthropic is returned with its status and `Retry-After`, before any stream byte, so the backend's own `provider_retry` handles it. An `error` event inside a stream, or a stream that ends before `message_stop`, becomes `response.failed` with the Anthropic error type as `code`. A half-built item is never closed.

## What is not supported

| Request | Answer |
| --- | --- |
| `previous_response_id`, `conversation`, `background: true` | 501. The adapter keeps no state; send the full `input`. |
| `GET /v1/responses/{id}` and other stored-response routes | 501. |
| Hosted tools (`file_search`, `web_search`, `code_interpreter`, `computer`, ...) | 400, and the message names the tool type and says server tools are unsupported. Only `function` tools are translated; a function tool's `strict` is passed through. |
| `file_id` images or files | 400. Send `image_url`, `file_data` or `file_url`. |
| Other content (audio, files of other types) | 400. |
| `text.format` `json_object`, or `json_schema` on a profile with `structured_output: unsupported`; `top_logprobs`, `logprobs`, ... | Dropped and reported in `X-Adapter-Ignored-Fields`, or 400 with `unsupported_fields: reject`. |
| `user` | Sent as `metadata.user_id` (an opaque id, at most 512 bytes; a longer one is dropped and listed in `X-Adapter-Ignored-Fields`). the matched profile's `extra_body.metadata` is merged into it (its keys win; `user_id: null` removes it). |
| `store`, `include`, `metadata`, `service_tier`, `prompt_cache_key`, `truncation`, ... | Dropped silently; they do not change the generated text. |

`pause_turn` (a server-tool loop that hit its limit) maps to `incomplete` and is **not** continued. It cannot occur here today, because the adapter forwards only client `function` tools and Anthropic returns `pause_turn` only for server tools.

## Upstream transport

The adapter sends the request with Go's `net/http` client; no Anthropic SDK is linked. It writes the Messages JSON itself, posts it once to `upstream.base_url` + `/v1/messages` (a path in the base URL is kept), and parses the reply itself, including the raw stream, so ping and unknown events are kept. Nothing is retried except by `upstream.stream_retry`. Besides the headers of the other `upstream` keys, a request carries `Accept` (`application/json`, or `text/event-stream` for a stream) and `User-Agent: jad-anthropic-adapter`, which `upstream.extra_headers` can replace. The request timeout is `upstream.request_timeout_ms` for both modes. Because the adapter builds the request itself, the adapter covers only what the Responses API can express. `top_k`, `stop_sequences`, server tools and reply blocks other than thinking, text and tool calls are not passed through. See `DECISIONS.md`.

## Not verified

- **Nothing has run against the real Anthropic API.** The tests use a fake upstream written from the Anthropic documentation. A live key could show differences in field shapes, the model table, or error behavior.
- Both agent backends were run through the adapter against that fake, for a tool-call turn with reasoning and an error event. No model answered.
- Nothing was run on Windows.
