# Go backend

## Build

The backend builds with plain `go build ./cmd/jad`: no cgo, no generator step. (Until native.fetch was removed it needed `go generate ./internal/tools/native` for Xberg's HTML converter; a leftover `internal/tools/native/html-to-markdown-rs_cgo_link.go` from that step now breaks the build and can be deleted.)

For a VPS release (backend binary and the `frontend_new/dist` bundle together, so `dist` is never stale), operators run `../scripts/build-release.sh`; `--dry-run` prints its steps.
It runs `npm run build` and the `astryx doctor --built` gate: coding-agent and executor sessions never run it except with `--dry-run`.

## Performance regressions

Timings differ between machines and runs, so none is stored in a test. Two checks split the work:

- **Allocations, in `go test`.** `TestSessionListAllocationsPerProfile` fails when a session list allocates much more per extra profile, as it would if a 304 loaded each profile again. Allocation counts are stable, so a failure is a real change in the work done.
- **Timings, by hand, on one machine.** Run the benchmark on the old code and on the new code and compare with `benchstat`:

```sh
cd backend-go
go test ./internal/app -run '^$' -bench ListSessionsProfiles -benchtime 50x -count=10 > /tmp/old.txt
# switch to the code under test, then:
go test ./internal/app -run '^$' -bench ListSessionsProfiles -benchtime 50x -count=10 > /tmp/new.txt
(cd /tmp && go run golang.org/x/perf/cmd/benchstat@latest old.txt new.txt)
```

Treat a difference under about 5% as noise: two runs of the same code showed +4% at p=0.009 for the 304 path. Do not commit the result files.

## Headless runs: `jad run`

`jad run` runs one turn of a session without a server and exits, for scripts and CI. It reads the same settings as the server, needs no `JAD_API_TOKEN`, and uses the same run route in-process, so the transcript and locks are the server's.

JAD reads exactly the invocation directory's `.jad/global.json`, or, only if absent, `G/global.json` (normally `~/.jad/global.json`). An invalid local file is an error, not a fallback. A regular `.jad/workspace.json` in the invocation directory selects that workspace; otherwise the first entry of the selected global file's `workspaces: [{id, path, label}]` array must be a valid workspace. There is no parent-directory search. `JAD_GLOBAL_DIR` overrides the global storage and catalog directory G; it changes the fallback directory rather than accepting a global-file path, and does not move storage to the local settings source. This build has no `--config` global-file option. See [workspace layout](../docs/design_workspace_layout.md) for the full contract.

```sh
jad run --session local:demo --profile dev/coder "Fix the failing test in sum.py"
echo "Summarize CHANGELOG.md" | jad run --session demo --format json -
jad run --session demo --format jsonl --timeout 10m "..." > events.jsonl
```

`--format text` prints the final answer; `json` one result object; `jsonl` every run-stream event, then `{"event":"result",...}`. Exit status: 0 completed, 1 failed or refused, 2 usage error, 124 `--timeout` reached, 130 interrupted. Logs go to `server.log_file` or stderr (`--log-level` overrides `server.log_level`).

## Evals: `jad eval`

`jad eval suite.json` runs a suite of tasks (format: `sample/schemes/eval/eval-suite.schema.json`, example: `sample/evals/smoke/suite.json`). Each attempt gets a fresh copy of the case's workspace and its own session, one headless turn, then the case's `checks` (shell commands that must exit 0) and `expect_text` patterns. The JSON report goes to stdout or `--out`; progress and a summary go to stderr; the exit status is 0 only when every attempt passed.

```sh
jad eval --out report.json ../sample/evals/smoke/suite.json
jad eval --cases '^fix-' --repeat 5 --parallel 2 suite.json
```

The case sessions are kept, so each transcript can be opened in the web UI. Keep `parallel` at or below `server.max_concurrent_runs`.

## Provider requests: `jad output`

`jad output <model-file>` shows the HTTP request jad would send to the provider for one model file, translated by the model's own `api` (`responses`, `chat_completions`, `anthropic_messages` or `gemini_interactions`) as a live run does: URL, headers, body, and the request fields the translator ignored (`X-Adapter-Ignored-Fields`). It runs the real prompt cache, Responses client and in-process translator against a transport that only records the request, so nothing is sent, no API key is read (`OPENAI_API_KEY` included) and no model file setting is bypassed: `extra_body`, `extra_headers`, `cache_profile`, `hosted_tools` and `efforts` all apply, and an adapter refusal exits 1 with its message. The credential header shows `<REDACTED:<api_key_env>>`. The request is a streaming one, as every jad run is.

```sh
jad output ../sample/model-chat-completions.json
jad output --format text --canonical --prompt "Fix the bug" ../sample/jad/models/cheap/haiku.json
jad output --effort high --system "Be brief." --tools @tools.json ~/.jad/models/openai/gpt-deep.json
echo '{"input":"hi","top_logprobs":3}' | jad output --request - ../sample/jad/models/cheap/haiku.json
```

`--format json` (default) prints one object (`model`, `api`, `method`, `url`, `headers`, `body`, `ignored_fields`), `body` only the translated body, `text` a readable request; `--canonical` adds the Responses request before translation. The input is `--prompt`, text piped on standard input, `--input` (a run input as JSON, `@file` or `-`) or a complete `--request`; the default prompt is `Hello`. `--system`, `--system-role`, `--tools`, `--effort` and `--prompt-cache-key` shape the request. A named `cache_profile` is read from `--cache-dir`, else from the `cache` folder beside a `models/<category>/<file>.json` path, else from the global folder's `cache`. A model file that sets `based_on` (a profile's own model) is refused: `jad output` reads one whole model file. `\u003c`, `\u003e` and `\u0026` in the body are shown as `<`, `>` and `&`. Exit status: 0 shown, 1 refused, 2 usage error.

## Tracing

Set `server.tracing.enabled` in `global.json` or `workspace.json` to export OpenTelemetry spans (one per run, model request and tool call, with GenAI attributes and token usage, never prompt or output text) over OTLP/HTTP with the JSON encoding to `server.tracing.endpoint` (`<endpoint>/v1/traces`), or to `OTEL_EXPORTER_OTLP_ENDPOINT`. Collector headers come from `OTEL_EXPORTER_OTLP_HEADERS`. See `DECISIONS.md` for the span shape.

```json
{"server": {"tracing": {"enabled": true, "endpoint": "http://127.0.0.1:4318"}}}
```

## Subscription sign-in was removed

Signing in with a ChatGPT or Claude subscription is not supported: the `openai-auth` and `claude-auth` commands, `auth_mode: "openai_oauth"`, `oauth_auth_file`, the `openai_oauth` setting and `anthropic.upstream.credential_file` were removed. A model file or setting that still has one of them fails to load with an error that says so; nothing falls back to an API key. Use an API key in the environment variable named by `api_key_env`. A credential file an earlier sign-in wrote (`~/.jad/auth/`) is not read or deleted. MCP server sign-in (`jad mcp login`) is separate and unchanged. See `DECISIONS.md`.

## Other provider protocols: `api` in `model.json`

jad speaks the Responses API. A model whose provider speaks another protocol names it in `api`, and jad translates in its own process: no adapter to start, no port, no second credential hop. The translation sits behind the ordinary Responses client (`internal/inprocess` answers its requests with the translator's handler), so `provider_retry`, the idle timeout, HTTP debug logging (of the real upstream call), tracing and `messages.jsonl` work as for any model. None of these protocols can run `hosted_tools`.

**Claude: `"api": "anthropic_messages"`.** The Anthropic translator (`internal/anthropicadapter`), run in process. `base_url` is the Anthropic API root (default `https://api.anthropic.com`), `api_key_env` defaults to `ANTHROPIC_API_KEY`, and the optional `anthropic` object takes the adapter's own config keys (thinking and effort per model, `stream_retry`, `extra_body`, `log`, ...), except `listen`, `caller_token_env` and `upstream.base_url`. Prompt caching is set by the model's `cache_profile` (below), not here. Example: `sample/jad/models/cheap/haiku.json`. The adapter's behaviour and limits are in `internal/anthropicadapter/README.md`. The standalone `anthropic-adapter` command was removed (see `DECISIONS.md`).

```json
{"schema_version": 1, "api": "anthropic_messages", "model": "claude-sonnet-5-5",
 "request": {"max_output_tokens": 16384, "reasoning": {"effort": "high"}},
 "cache_profile": "anthropic-5m",
 "anthropic": {"default_profile": {"thinking": "adaptive", "display": "summarized", "fixed_sampling": true}}}
```

**OpenAI-compatible servers: `"api": "chat_completions"`.** `internal/chatadapter` calls `{base_url}/chat/completions` (vLLM, Ollama, llama.cpp, LM Studio, DeepSeek, Groq, gateways) and streams the answer back as Responses events. Function tools, tool rounds, images and files in user messages, reasoning text (`reasoning_content` or `reasoning` deltas become a reasoning item), structured output (`text.format`) and usage are translated. The optional `chat_completions` object sets `max_tokens_field`, `include_usage`, `system_role`, `reasoning_fields`, `echo_reasoning_field`, `missing_tool_result_text`, `request_timeout_ms`, `max_event_bytes`, `max_request_bytes`, `extra_headers` and `extra_body` (an object merges key by key into one the adapter builds, `null` removes a key); the schema has their defaults. Examples: `sample/model-chat-completions.json` (Ollama), `sample/model-chat-completions-deepseek.json` (DeepSeek's official API; `echo_reasoning_field` opts in to sending reasoning text back as `reasoning_content`) and `sample/model-chat-completions-openrouter.json` (OpenRouter). They are starting points, not checked against live servers.

**Gemini: `"api": "gemini_interactions"`.** `internal/geminiadapter` calls Google's Gemini [Interactions API](https://aistudio.google.com/api-reference/interactions.openapi.json) (`POST {base_url}/interactions`, CreateModelInteraction) as a model call and streams the answer back as Responses events. It is not `generateContent` and not Google's OpenAI-compatible endpoint. Starting point: `sample/model-gemini-interactions.json` (settings schema `sample/schemes/models/gemini-interactions.schema.json`, referenced by `model.schema.json`).

```json
{"schema_version": 1, "provider": "google", "api": "gemini_interactions", "api_key_env": "GEMINI_API_KEY",
 "model": "gemini-2.5-pro", "cache_profile": "standard", "request": {"max_output_tokens": 8192},
 "gemini_interactions": {"request_timeout_ms": 300000, "extra_body": {"labels": {"app": "jad"}}}}
```

- **Endpoint and key.** `base_url` is the versioned API base; `/interactions` is appended and nothing else is guessed (default `https://generativelanguage.googleapis.com/v1beta`; an override such as a proxy is used as written, minus trailing slashes, and needs a host and no user info, query or fragment). The key comes from `api_key_env` (default `GEMINI_API_KEY`, whatever the provider) and is sent only as `x-goog-api-key` to that one URL. Redirects are never followed, so the key cannot reach another host, and no header of the caller is forwarded. Use HTTPS for anything that is not a trusted local endpoint. The key is withheld from errors: a provider diagnostic field (error code or message) that contains it is replaced whole. HTTP debug logging redacts the `x-goog-api-key` header, like other credential headers; bodies are not scrubbed, so a debug capture of request or response bodies holds prompts, tool output and whatever secrets they contain.
- **Model-owned settings (`gemini_interactions`).** Absent or `null` means the defaults. `request_timeout_ms` (600000, at most 3600000, the whole call with its body), `max_request_bytes` (64 MiB), `max_event_bytes` (16 MiB, one SSE event), `max_response_bytes` (64 MiB, a JSON body or the stream in total), `extra_headers` and `extra_body` (extra top-level request fields such as `labels`, `safety_settings` or `service_tier`, sent as written; `null` removes a key). The credentials, framing headers and the fields the adapter builds or fixes (`model`, `input`, `tools`, `generation_config`, `store`, `stream`, the cache and continuation selectors, ...) are refused. A profile's own model cannot set them but inherits its base's; another `api` with this object fails to load.
- **What is translated.** Text and image input (`input_image` as an inline base64 data URL or an http(s) URL, never fetched), `instructions` and system/developer messages (joined as `system_instruction`), function tools, `tool_choice`, `max_output_tokens`, `temperature`, `top_p`, `reasoning.effort` (`minimal` to `xhigh`) and `summary` (`auto` or `none`), `text.format` (`text`, `json_object`, `json_schema`; the schema is passed as written and `strict` is not a Gemini guarantee), and tool rounds. Hosted tools, files and file ids, `previous_response_id`, `conversation`, `store: true`, `background: true` and other controls Gemini has no equivalent for fail with a 400 that names the field; they are not dropped (`store` and `background` set to `false` are accepted). A request with `stream: true` is streamed (SSE) from Gemini, one without is answered from a single JSON body. Output is text, reasoning summaries and function calls only: Gemini's text annotations (citations) are dropped, so `output_text.annotations` is always empty.
- **Stateless replay.** Every request sends the full history with `store: false`; the adapter keeps no state and stored-response routes answer 501. Thought summaries come back as reasoning items. A Gemini thought signature, which Gemini wants back with its tool round, travels in the item's `encrypted_content` (a tagged encoding, not encryption, and not authenticated) and is replayed from the history only when it carries the adapter's tag and decodes and validates; that proves its format, not that the adapter wrote it. Other or damaged content gives no thought and no signature, and an unsigned thought is shown but never replayed.
- **Results and failures.** A completed interaction, and `requires_action` with function calls, is a completed response (so the runner runs the calls); `incomplete` is incomplete and runs no call; `failed`, `cancelled` and `requires_continuation` are failed responses; an unknown or non-final status, a call to a function the request did not offer, or output the adapter cannot translate faithfully is an error, never a completed response. A 4xx or 5xx HTTP answer from Gemini keeps its status, and a valid `Retry-After` (no other header), so `provider_retry` applies; another status is a 502. A stream that fails before any interaction is known (its first event an error, a timeout, an unreadable stream) is answered as a JSON error with the adapter's own status instead: 400 for input too long, 504 for the timeout, otherwise 502. A later failure, once the interaction is known, is a failed response (`response.failed` in a stream), and nothing of that attempt is committed or run. The adapter's own normalization sets the code `context_length_exceeded` only for a clear input-too-long error (Gemini's `context_length_exceeded` or its "input token count ... exceeds the maximum number of tokens allowed" wording), not for a quota or per-minute token limit. Whether the runner then compacts is a separate, configurable decision: it matches `compaction.overflow.patterns` as case-insensitive substrings against the provider's error code and message, and that message includes Google's own text, so an ordinary error whose wording contains a pattern (for example "context length" or "too many tokens") also starts the overflow compaction. The message repeats at most a bounded excerpt of Google's error code and message, not other body text or headers.
- **Usage and cost.** The last cumulative usage snapshot of a response is its usage (snapshots are never added up). `total_input_tokens` is the input with `total_cached_tokens` as its cached part, `total_output_tokens` the output with `total_thought_tokens` as its reasoning part; tool-use tokens are not counted. Missing usage is unknown, not zero. `pricing` in the model file prices input, cached input and output at one rate each: Gemini's context-length tiers and cache storage are not modelled.
- **Caching.** Gemini caches implicitly and takes no cache directive, so `cache_profile` may only be `disabled` (or absent) or the bare `standard`, which sends nothing and requests no cache write; `advanced`, a named profile, a provider or a TTL is refused at load. Explicit caches (`cached_content`) are not supported. Provider-reported cached tokens are still priced.
- **Tested versus live.** The wire shapes are pinned by offline fixtures built from the OpenAPI document (v1beta) and local servers, including a full tool round through the runner; no live Gemini call was made, so which models an account offers, preview-only features and the live error texts are unverified. The OpenAPI document may change.

## Prompt caching: `cache_profile` in `model.json`

Prompt caching is a model-level setting handled by the cache manager (`internal/promptcache`), between the session core and the HTTP client. `model.json` takes one optional string, `cache_profile`:

- **Omitted or `"disabled"`** (built in, default): jad sends no cache setting. A model that sets `request.prompt_cache_options` or an Anthropic `extra_body.cache_control` by hand works with this; with any other profile it fails to load, because the profile would manage the same setting.
- **`"standard"`** (built in, opt-in): `api: responses` sends `prompt_cache_options: {"mode": "implicit"}`, `api: anthropic_messages` sends a top-level automatic `cache_control` (an agent that appends changing notes or a plan prompt after the history should prefer an advanced profile, see `internal/anthropicadapter/README.md`), `api: chat_completions` and `api: gemini_interactions` send nothing (Gemini accepts only `standard` and `disabled`, see its protocol notes above).
- **A name**: the file `<catalogs.cache>/<name>.json` (default `G/cache/`, flat files, read-only in every sandbox; schema `sample/schemes/models/cache-profile.schema.json`, samples `sample/jad/cache/`). `mode: advanced` places up to four breakpoints (`system`, `compaction_cache`, `last_turn`, `last_step`) with their own TTLs and strides. `standard.json` and `disabled.json` are refused. A profile's own model inherits its base's `cache_profile`.

`anthropic.cache` and `anthropicadapter.EmbeddedCacheDefault` were removed. A model file that still has `anthropic.cache` fails to load with a message that says what to do; a model on an older or non-OpenAI Responses server that refuses `prompt_cache_options` can omit `cache_profile` or set `"cache_profile": "disabled"`. Cache profiles are managed through `/api/catalog/cache` and `jad check` covers the folder; editing a profile reloads the sessions that use it.
