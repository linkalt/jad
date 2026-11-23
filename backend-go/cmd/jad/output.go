package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"jad/backend-go/internal/inprocess"
	"jad/backend-go/internal/openaiapi"
	"jad/backend-go/internal/promptcache"
	"jad/backend-go/internal/providerprotocol"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
)

const outputUsage = `usage: jad output [--format json|body|text] [--canonical] [--effort <name>]
                  [--prompt <text> | --input <json|@file|->] [--system <text>]
                  [--system-role system|developer] [--tools <json|@file|->]
                  [--request <json|@file|->] [--cache-dir <dir>]
                  [--prompt-cache-key <key>] <model-file>

Shows the HTTP request jad would send to the provider for one model file, translated by the
model's own "api" (responses, chat_completions, anthropic_messages, gemini_interactions)
exactly as a live run does: the URL, the headers, the body, and the request fields the
translator ignored. Nothing is sent: no network call is made, no API key is read, and the
credential in the headers is shown as <REDACTED:<api_key_env>>.

The request is a streaming one, as every jad run is. Without --prompt, --input, --request
or text piped on standard input, the prompt is "Hello".

  --format json|body|text  json (default): the request as one object (model, api, method, url,
                           headers, body, ignored_fields); body: only the translated body;
                           text: the request line, headers and body for reading
  --canonical              also show the Responses request jad built before translation
                           (json and text only)
  --prompt <text>          the user prompt (standard input when it is piped and no
                           input flag is given)
  --input <json|@file|->   the run input as a JSON string, item or item array, as "jad run"
                           stores it; "@file" reads a file, "-" standard input
  --system <text>          a system prompt, sent as the model's configured prompt
  --system-role <role>     system (default) or developer
  --tools <json|@file|->   a JSON array of Responses function tools to offer
  --request <json|@file|-> a complete Responses request object, sent through the translator
                           as written ("model" defaults to the model file's); excludes
                           --prompt, --input, --system, --system-role, --tools and
                           --prompt-cache-key
  --effort <name>          the reasoning effort, one the model file lists in "efforts"
  --cache-dir <dir>        where a named cache_profile is read from (default: the cache
                           folder beside a models/<category>/<file>.json path, else the
                           global folder's cache)
  --prompt-cache-key <key> the prompt_cache_key to send (default: "jad-output" when the model
                           file sets prompt_cache_key "session", else none)

Only one of --input, --tools and --request may read standard input ("-"). Put the flags before
the model file.

Exit status: 0 shown, 1 the model file or the request was refused, 2 usage error.
`

const (
	outputFormatBody = "body"

	// outputPlaceholderKey is the credential every captured request carries instead of a
	// real key: it keeps the client from reading OPENAI_API_KEY and lets each translator's
	// credential check pass. It is replaced in the shown headers.
	outputPlaceholderKey = "jad-output-placeholder-key"

	// outputPromptCacheKey is the prompt_cache_key a model with prompt_cache_key "session"
	// shows: a live run derives it from the session, which this command has none of.
	outputPromptCacheKey = "jad-output"

	outputDefaultPrompt = "Hello"
)

// outputRequest is the request jad output shows.
type outputRequest struct {
	Model         string            `json:"model"`
	API           string            `json:"api"`
	Method        string            `json:"method"`
	URL           string            `json:"url"`
	Headers       map[string]string `json:"headers"`
	Body          json.RawMessage   `json:"body"`
	IgnoredFields []string          `json:"ignored_fields,omitempty"`
	CanonicalBody json.RawMessage   `json:"canonical_body,omitempty"`
}

// runOutputCommand runs "jad output": it loads one model file, builds the Responses request
// a run would send, and shows what the model's translator turns it into.
func runOutputCommand(args []string, streams commandStreams) error {
	flags := flag.NewFlagSet("jad output", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	format := flags.String("format", formatJSON, "json, body or text")
	canonical := flags.Bool("canonical", false, "also show the Responses request before translation")
	prompt := flags.String("prompt", "", "the user prompt")
	system := flags.String("system", "", "a system prompt")
	systemRole := flags.String("system-role", "system", "system or developer")
	inputArg := flags.String("input", "", "the run input as JSON, @file or -")
	toolsArg := flags.String("tools", "", "a JSON array of function tools, @file or -")
	requestArg := flags.String("request", "", "a Responses request as JSON, @file or -")
	effort := flags.String("effort", "", "the reasoning effort")
	cacheDir := flags.String("cache-dir", "", "the cache profile folder")
	cacheKey := flags.String("prompt-cache-key", "", "the prompt_cache_key to send")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(streams.stdout, outputUsage)
			return &exitError{code: 0}
		}
		return usageError("%v\n\n%s", err, outputUsage)
	}
	if flags.NArg() != 1 {
		return usageError("name one model file, after the flags\n\n%s", outputUsage)
	}
	modelPath := flags.Arg(0)
	explicit := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	switch *format {
	case formatJSON, formatText, outputFormatBody:
	default:
		return usageError("--format must be json, body or text, not %q", *format)
	}
	if *canonical && *format == outputFormatBody {
		return usageError("--canonical shows more than the body: use --format json or text")
	}
	if explicit["request"] {
		for _, name := range []string{"prompt", "system", "system-role", "input", "tools", "prompt-cache-key"} {
			if explicit[name] {
				return usageError("--request is a complete request: it excludes --%s", name)
			}
		}
	}
	if explicit["prompt"] && explicit["input"] {
		return usageError("--prompt and --input both set the input: use one")
	}
	if *systemRole != "system" && *systemRole != "developer" {
		return usageError("--system-role must be system or developer, not %q", *systemRole)
	}
	if explicit["prompt"] && strings.TrimSpace(*prompt) == "" {
		return usageError("--prompt is empty")
	}

	stdin := &outputStdin{reader: streams.stdin}
	var request, input, tools []byte
	var err error
	for _, arg := range []struct {
		name  string
		value string
		out   *[]byte
	}{{"request", *requestArg, &request}, {"input", *inputArg, &input}, {"tools", *toolsArg, &tools}} {
		if !explicit[arg.name] {
			continue
		}
		if *arg.out, err = stdin.argument(arg.name, arg.value); err != nil {
			return err
		}
	}
	text := *prompt
	if !explicit["prompt"] && !explicit["input"] && !explicit["request"] {
		piped, err := stdin.piped()
		if err != nil {
			return err
		}
		text = firstNonEmpty(piped, outputDefaultPrompt)
	}

	model, err := sessionfs.LoadModelFile(modelPath, sessionfs.LoadModelOptions{
		CacheDir: outputCacheDir(modelPath, *cacheDir),
		Effort:   *effort,
	})
	if err != nil {
		return err
	}
	body, err := outputBody(model, outputInputs{
		request: request, input: input, tools: tools, prompt: text,
		system: *system, systemRole: *systemRole,
		cacheKey: outputCacheKey(model, explicit["prompt-cache-key"], *cacheKey),
	})
	if err != nil {
		return err
	}
	shown, err := captureRequest(context.Background(), model, body)
	if err != nil {
		return err
	}
	if *canonical {
		shown.CanonicalBody = jsonOrString(shown.canonical)
	}
	return writeOutput(streams.stdout, *format, shown)
}

// outputStdin hands standard input to at most one consumer.
type outputStdin struct {
	reader io.Reader
	used   bool
}

// argument resolves a JSON flag value: "-" is standard input, "@file" a file, anything else
// the JSON itself.
func (s *outputStdin) argument(name, value string) ([]byte, error) {
	var data []byte
	var err error
	switch {
	case value == "-":
		if s.used {
			return nil, usageError("only one of --input, --tools and --request may read standard input")
		}
		s.used = true
		if s.reader == nil {
			return nil, usageError("--%s: no standard input", name)
		}
		data, err = readCapped(s.reader)
	case strings.HasPrefix(value, "@"):
		var file *os.File
		if file, err = os.Open(value[1:]); err == nil {
			defer file.Close()
			data, err = readCapped(file)
		}
	default:
		data = []byte(value)
	}
	if err != nil {
		return nil, usageError("--%s: %v", name, err)
	}
	data = bytes.TrimSpace(data)
	if len(data) == 0 {
		return nil, usageError("--%s is empty", name)
	}
	return data, nil
}

// piped returns the text piped on standard input, "" when there is none (a terminal, no
// input, or an input that another flag already read).
func (s *outputStdin) piped() (string, error) {
	if s.used || s.reader == nil || isTerminal(s.reader) {
		return "", nil
	}
	s.used = true
	data, err := readCapped(s.reader)
	if err != nil {
		return "", fmt.Errorf("read the prompt from standard input: %w", err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", nil
	}
	return strings.TrimRight(string(data), "\r\n"), nil
}

// readCapped reads at most execInputMaxBytes.
func readCapped(reader io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, execInputMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > execInputMaxBytes {
		return nil, fmt.Errorf("more than %d bytes", execInputMaxBytes)
	}
	return data, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// outputCacheDir is the folder a named cache_profile is read from: the explicit one, else
// the cache folder beside a <root>/models/<category>/<file>.json path, else the global
// folder's cache; "" when none exists (only the built-in profiles then resolve).
func outputCacheDir(modelPath, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if absolute, err := filepath.Abs(modelPath); err == nil {
		modelsDir := filepath.Dir(filepath.Dir(absolute))
		if filepath.Base(modelsDir) == "models" {
			if dir := filepath.Join(filepath.Dir(modelsDir), "cache"); isDirectory(dir) {
				return dir
			}
		}
	}
	if cwd, err := os.Getwd(); err == nil {
		if global, err := sessionfs.DefaultGlobalDir(cwd); err == nil {
			if dir := filepath.Join(global, "cache"); isDirectory(dir) {
				return dir
			}
		}
	}
	return ""
}

func isDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// outputCacheKey is the prompt_cache_key to build the request with: the flag when set, else
// a fixed key for a model that asks for a per-session one, else none.
func outputCacheKey(model sessionfs.Model, flagSet bool, flagValue string) string {
	switch {
	case flagSet:
		return flagValue
	case model.PromptCacheKey == sessionfs.PromptCacheKeySession:
		return outputPromptCacheKey
	}
	return ""
}

// outputInputs are the request-building flags after their values were read.
type outputInputs struct {
	request, input, tools []byte
	prompt                string
	system, systemRole    string
	cacheKey              string
}

// outputBody builds the canonical Responses request: --request as given, else the model's
// request fields, prompt, tools and hosted tools exactly as a run builds them.
func outputBody(model sessionfs.Model, in outputInputs) (json.RawMessage, error) {
	if in.request != nil {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(in.request, &fields); err != nil || fields == nil {
			return nil, usageError("--request must be a JSON object")
		}
		if _, hasModel := fields["model"]; hasModel {
			return in.request, nil
		}
		name, _ := json.Marshal(model.Name)
		fields["model"] = name
		return json.Marshal(fields)
	}
	rawInput := in.input
	if rawInput == nil {
		rawInput, _ = json.Marshal(in.prompt)
	}
	history, err := session.NormalizeInput(rawInput)
	if err != nil {
		return nil, usageError("the input: %v", err)
	}
	var tools []json.RawMessage
	if in.tools != nil {
		if err := json.Unmarshal(in.tools, &tools); err != nil {
			return nil, usageError("--tools must be a JSON array of tool objects: %v", err)
		}
		for index, tool := range tools {
			var object map[string]json.RawMessage
			if json.Unmarshal(tool, &object) != nil || object == nil {
				return nil, usageError("--tools entry %d is not a JSON object", index)
			}
		}
	}
	settings := session.ModelSettings{
		Model:          model.Name,
		Request:        model.Request,
		HostedTools:    model.HostedTools,
		PromptCacheKey: in.cacheKey,
	}
	if in.system != "" {
		settings.PromptRole, settings.PromptText = in.systemRole, in.system
	}
	body, err := session.BuildRequestWithTools(settings, history, tools)
	if err != nil {
		return nil, fmt.Errorf("build the request: %w", err)
	}
	return body, nil
}

// capturedRequest is the one request the capture transport saw.
type capturedRequest struct {
	method string
	url    string
	header http.Header
	body   []byte
}

// outputCaptured is the error the capture transport answers with. It is permanent, so no
// layer retries it.
type outputCaptured struct{}

func (outputCaptured) Error() string   { return "request captured; nothing was sent" }
func (outputCaptured) Permanent() bool { return true }

// captureTransport records the request it is asked to send and fails it, so the real
// client and translator run up to the wire without any network I/O.
type captureTransport struct {
	mu    sync.Mutex
	got   *capturedRequest
	calls int
}

func (c *captureTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	var body []byte
	if request.Body != nil {
		data, err := io.ReadAll(request.Body)
		_ = request.Body.Close()
		if err != nil {
			return nil, err
		}
		body = data
	}
	c.mu.Lock()
	c.calls++
	if c.got == nil {
		c.got = &capturedRequest{method: request.Method, url: request.URL.String(), header: request.Header.Clone(), body: body}
	}
	c.mu.Unlock()
	return nil, outputCaptured{}
}

// captured returns the first request seen (nil when none) and how many were attempted.
func (c *captureTransport) captured() (*capturedRequest, int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.got, c.calls
}

// ignoredFieldsHeader is the response header a translator lists the request fields it did
// not send in.
const ignoredFieldsHeader = "X-Adapter-Ignored-Fields"

// ignoredSpy remembers the ignored-fields header of the translator's answer.
type ignoredSpy struct {
	next http.RoundTripper
	mu   sync.Mutex
	last string
}

func (s *ignoredSpy) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := s.next.RoundTrip(request)
	if response != nil {
		s.mu.Lock()
		s.last = response.Header.Get(ignoredFieldsHeader)
		s.mu.Unlock()
	}
	return response, err
}

func (s *ignoredSpy) ignored() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for _, name := range strings.Split(s.last, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

// shownRequest is an outputRequest with the pre-translation body kept aside.
type shownRequest struct {
	outputRequest
	canonical []byte
	// attempts is how many provider requests the stack made: one, since nothing retries.
	attempts int
}

// captureRequest sends body through the model's real client stack (prompt cache, Responses
// client, in-process translator) into a transport that records the provider request.
func captureRequest(ctx context.Context, model sessionfs.Model, body json.RawMessage) (*shownRequest, error) {
	ctx, prepared, err := promptcache.PrepareWithOptions(ctx, model.API, model.CacheProfile, body, promptcache.PrepareOptions{
		OpenRouter: promptcache.IsOpenRouterTarget(model.Provider, model.BaseURL),
	})
	if err != nil {
		return nil, fmt.Errorf("prompt cache: %w", err)
	}
	descriptor, known := providerprotocol.Lookup(model.API)
	if !known {
		return nil, fmt.Errorf("api %q is not known", model.API)
	}
	capture := &captureTransport{}
	config := openaiapi.Config{
		APIKey:  outputPlaceholderKey,
		BaseURL: model.BaseURL,
		// One attempt: a retry would only capture the same request again.
		Retry: &openaiapi.RetryConfig{MaxRetries: 0},
	}
	var spy *ignoredSpy
	if descriptor.NewHandler == nil {
		config.HTTPClient = &http.Client{Transport: capture}
		config.ExtraHeaders = model.ExtraHeaders
	} else {
		logger := slog.New(slog.DiscardHandler)
		translator, err := descriptor.NewHandler(model.ProtocolSettings, model.BaseURL, providerprotocol.BuildDeps{
			Upstream: &http.Client{Transport: capture},
			Logger:   logger,
		})
		if err != nil {
			return nil, fmt.Errorf("%s: %w", descriptor.SettingsKey, err)
		}
		spy = &ignoredSpy{next: &inprocess.Transport{Handler: translator, Logger: logger}}
		config.HTTPClient = &http.Client{Transport: spy}
		config.BaseURL = "http://in-process.invalid/v1"
	}
	streamErr := openaiapi.NewClient(config).Stream(ctx, prepared, func(openaiapi.Event) error { return nil })
	got, attempts := capture.captured()
	if got == nil {
		if streamErr == nil {
			streamErr = errors.New("no request was produced")
		}
		return nil, fmt.Errorf("the request was refused before it was sent: %w", streamErr)
	}
	shown := &shownRequest{canonical: prepared, attempts: attempts, outputRequest: outputRequest{
		Model:   model.Name,
		API:     model.API,
		Method:  got.method,
		URL:     got.url,
		Headers: redactedHeaders(got.header, model.APIKeyEnv),
		Body:    jsonOrString(got.body),
	}}
	if spy != nil {
		shown.IgnoredFields = spy.ignored()
	}
	return shown, nil
}

// redactedHeaders flattens the headers (repeated values joined with ", ") and replaces the
// placeholder credential with the name of the variable a live run reads it from.
func redactedHeaders(header http.Header, apiKeyEnv string) map[string]string {
	label := "<REDACTED>"
	if apiKeyEnv != "" {
		label = "<REDACTED:" + apiKeyEnv + ">"
	}
	shown := make(map[string]string, len(header))
	for name, values := range header {
		shown[name] = strings.ReplaceAll(strings.Join(values, ", "), outputPlaceholderKey, label)
	}
	return shown
}

// jsonOrString is data as a JSON value: itself when valid JSON, otherwise a JSON string.
// The \u003c, \u003e and \u0026 escapes Go's encoder writes for <, > and & are shown as the
// characters, which mean the same: a prompt or tool schema reads as written.
func jsonOrString(data []byte) json.RawMessage {
	if json.Valid(data) {
		return unescapeHTML(data)
	}
	quoted, _ := json.Marshal(string(data))
	return quoted
}

// unescapeHTML replaces \u003c, \u003e and \u0026 inside the strings of valid JSON.
func unescapeHTML(data []byte) []byte {
	if !bytes.Contains(data, []byte(`\u00`)) {
		return data
	}
	out := make([]byte, 0, len(data))
	inString := false
	for i := 0; i < len(data); i++ {
		c := data[i]
		switch {
		case !inString:
			inString = c == '"'
		case c == '"':
			inString = false
		case c == '\\' && i+1 < len(data):
			if i+5 < len(data) && data[i+1] == 'u' {
				if r, ok := htmlEscapes[strings.ToLower(string(data[i+2:i+6]))]; ok {
					out = append(out, r)
					i += 5
					continue
				}
			}
			out = append(out, c, data[i+1])
			i++
			continue
		}
		out = append(out, c)
	}
	return out
}

// htmlEscapes are the four hex digits of the escapes unescapeHTML undoes.
var htmlEscapes = map[string]byte{"003c": '<', "003e": '>', "0026": '&'}

// writeOutput prints the request in the chosen format.
func writeOutput(out io.Writer, format string, shown *shownRequest) error {
	switch format {
	case outputFormatBody:
		return encodeIndented(out, shown.Body)
	case formatText:
		return writeOutputText(out, shown)
	}
	return encodeIndented(out, shown.outputRequest)
}

// encodeIndented writes value as indented JSON without escaping <, > and &, so the
// <REDACTED:...> label and prompt text read as written.
func encodeIndented(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

func writeOutputText(out io.Writer, shown *shownRequest) error {
	var text bytes.Buffer
	fmt.Fprintf(&text, "%s %s\n", shown.Method, shown.URL)
	names := make([]string, 0, len(shown.Headers))
	for name := range shown.Headers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fmt.Fprintf(&text, "%s: %s\n", name, shown.Headers[name])
	}
	if len(shown.IgnoredFields) > 0 {
		fmt.Fprintf(&text, "\nignored request fields (not sent): %s\n", strings.Join(shown.IgnoredFields, ", "))
	}
	text.WriteString("\n")
	if err := encodeIndented(&text, shown.Body); err != nil {
		return err
	}
	if len(shown.CanonicalBody) > 0 {
		text.WriteString("\ncanonical Responses request (before translation):\n")
		if err := encodeIndented(&text, shown.CanonicalBody); err != nil {
			return err
		}
	}
	_, err := out.Write(text.Bytes())
	return err
}
