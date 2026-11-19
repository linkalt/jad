package tools

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strconv"
	"strings"
)

// Status is the status field in the textual native-tool result envelope.
type Status string

const (
	StatusOK                  Status = "ok"
	StatusNotFound            Status = "not_found"
	StatusForbidden           Status = "forbidden"
	StatusInvalidInput        Status = "invalid_input"
	StatusUnsupportedEncoding Status = "unsupported_encoding"
	StatusBlocked             Status = "blocked"
	StatusError               Status = "error"
)

// Information preserves the insertion order used by the TypeScript renderer.
type Information struct {
	Key   string
	Value any
}

// Content optionally appends a bounded or streamed content section to a result.
type Content struct {
	Text     string
	Encoding string
}

// ResultOptions describes the stable text envelope returned by native tools.
type ResultOptions struct {
	ID          string
	Status      Status
	Summary     string
	Information []Information
	Content     *Content
}

func RenderToolResult(options ResultOptions) (string, error) {
	header, err := MarshalJSON(struct {
		ID      string `json:"id"`
		Status  Status `json:"status"`
		Summary string `json:"summary"`
	}{ID: options.ID, Status: options.Status, Summary: options.Summary})
	if err != nil {
		return "", err
	}
	lines := []string{string(header), "", "--- INFORMATION ---"}
	for _, item := range options.Information {
		lines = append(lines, item.Key+": "+valueText(item.Value))
	}
	if options.Content != nil {
		encoding := options.Content.Encoding
		if encoding != "base64" {
			encoding = "utf8"
		}
		token, err := contentToken(options.Content.Text)
		if err != nil {
			return "", err
		}
		lines = append(lines, "", fmt.Sprintf("--- CONTENT token=%s encoding=%s ---", token, encoding), options.Content.Text, fmt.Sprintf("--- END CONTENT token=%s ---", token))
	}
	return strings.Join(lines, "\n") + "\n", nil
}

// AppendContent adds a content section to a result RenderToolResult produced without
// one, in the same layout RenderToolResult gives a result that has one.
func AppendContent(result string, content Content) (string, error) {
	encoding := content.Encoding
	if encoding != "base64" {
		encoding = "utf8"
	}
	token, err := contentToken(content.Text)
	if err != nil {
		return "", err
	}
	return result + fmt.Sprintf("\n--- CONTENT token=%s encoding=%s ---\n%s\n--- END CONTENT token=%s ---\n", token, encoding, content.Text, token), nil
}

func executionErrorOptions(id string, status Status, code, summary string, information ...Information) ResultOptions {
	entries := []Information{{Key: "error_type", Value: "execution"}, {Key: "error_code", Value: code}}
	entries = append(entries, information...)
	return ResultOptions{ID: id, Status: status, Summary: summary, Information: entries}
}

// ExecutionErrorResult builds a dual v1/v2 error Result using the canonical v1
// execution-error options while keeping v2 to {"error": code}.
func ExecutionErrorResult(id string, status Status, code, summary string, information ...Information) Result {
	opts := executionErrorOptions(id, status, code, summary, information...)
	return Result{
		Error: code,
		Meta: ToolMeta{
			V:      1,
			OK:     false,
			Code:   code,
			Status: status,
		},
		V1: &opts,
	}
}

func ExecutionError(id string, status Status, code, summary string, information ...Information) string {
	result, err := RenderToolResult(executionErrorOptions(id, status, code, summary, information...))
	if err != nil {
		return ""
	}
	return result
}

func schemaErrorOptions(id, summary string, issues []ArgumentIssue, example json.RawMessage) ResultOptions {
	switch len(issues) {
	case 0:
	case 1:
		summary += ": 1 issue"
	default:
		summary = fmt.Sprintf("%s: %d issues", summary, len(issues))
	}
	entries := []Information{{Key: "error_type", Value: "schema"}, {Key: "error_code", Value: "validation_failed"}}
	for index, line := range DescribeArgumentIssues(issues) {
		entries = append(entries, Information{Key: fmt.Sprintf("issue_%d", index+1), Value: line})
	}
	if len(example) > 0 {
		entries = append(entries, Information{Key: "example_operation", Value: example})
	}
	return ResultOptions{ID: id, Status: StatusInvalidInput, Summary: summary, Information: entries}
}

func SchemaError(id, summary string, issues []ArgumentIssue, example json.RawMessage) string {
	result, err := RenderToolResult(schemaErrorOptions(id, summary, issues, example))
	if err != nil {
		return ""
	}
	return result
}

func unknownToolOptions(id, name string) ResultOptions {
	return executionErrorOptions(id, StatusError, "unknown_tool", fmt.Sprintf("Tool %s is not available", name), Information{Key: "tool", Value: name})
}

func UnknownToolError(id, name string) string {
	result, err := RenderToolResult(unknownToolOptions(id, name))
	if err != nil {
		return ""
	}
	return result
}

func invalidArgumentsJSONOptions(id, name string, example json.RawMessage) ResultOptions {
	return schemaErrorOptions(id, fmt.Sprintf("Invalid JSON arguments for %s", name), []ArgumentIssue{
		literalArgumentIssue("", "tool arguments must be valid JSON"),
	}, example)
}

func InvalidArgumentsJSONError(id, name string, example json.RawMessage) string {
	result, err := RenderToolResult(invalidArgumentsJSONOptions(id, name, example))
	if err != nil {
		return ""
	}
	return result
}

func valueText(value any) string {
	if text, ok := value.(string); ok {
		if strings.Contains(text, "\n") {
			encoded, err := MarshalJSON(text)
			if err == nil {
				return string(encoded)
			}
		}
		return text
	}
	if value == nil {
		return "null"
	}
	if number, ok := value.(json.Number); ok {
		return number.String()
	}
	if boolean, ok := value.(bool); ok {
		return fmt.Sprint(boolean)
	}
	if stringer, ok := value.(fmt.Stringer); ok {
		return stringer.String()
	}
	encoded, err := MarshalJSON(value)
	if err != nil {
		return "null"
	}
	return string(encoded)
}

// MarshalJSON is the one marshaler for the bytes the model and messages.jsonl see: compact,
// with <, > and & left as they are, and the U+2028/U+2029 separators written raw inside
// strings, which is what JavaScript's JSON.stringify prints. Everything that reaches a
// json.RawMessage has to be encoded this way, because json.Marshal of a RawMessage would
// HTML-escape it again.
func MarshalJSON(value any) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return replaceJSONStringSeparators(bytes.TrimSuffix(buffer.Bytes(), []byte{'\n'})), nil
}

func contentToken(content string) (string, error) {
	for {
		var random [16]byte
		if _, err := io.ReadFull(rand.Reader, random[:]); err != nil {
			return "", fmt.Errorf("generate content token: %w", err)
		}
		token := "r_" + base64.RawURLEncoding.EncodeToString(random[:])
		if !strings.Contains(content, "--- END CONTENT token="+token+" ---") {
			return token, nil
		}
	}
}

// ResultFormat selects the model-visible tool output format.
type ResultFormat string

const (
	ResultFormatV1 ResultFormat = "v1"
	ResultFormatV2 ResultFormat = "v2"

	// DefaultResultFormat is the format used when neither execution nor catalog specifies one.
	DefaultResultFormat = ResultFormatV2
)

// Result is the structured result returned by converted tools (ExecuteResult).
// Model-visible fields (v2): Error, Msg, Retry, Fix, Head, Body, Enc, Notes.
// Compatibility-only fields (v1, deleted in P5): V1, V1ExtraContent.
// Runtime meta-only field (never rendered in v2 model text): Meta.
type Result struct {
	Error string        // "" = success; otherwise stable snake_case error code (model-visible)
	Msg   string        // agent-actionable detail only when Error alone is insufficient (model-visible)
	Retry bool          // true when retrying the same call may succeed (model-visible)
	Fix   any           // optional corrected argument hint (e.g. {"allowed":[...]}) (model-visible)
	Head  []Information // ordered extra head fields (omitted when zero/empty; shared keys preferred) (model-visible)
	Body  string        // raw UTF-8 text (or base64 if Enc == "base64") (model-visible)
	Enc   string        // "" (utf8) or "base64" (model-visible)
	Notes []string      // wrapper-appended agent reports (post_edit, post_tool, shell_changes) (model-visible)
	Meta  ToolMeta      // runtime non-UI core metadata; never rendered in v2 model text

	// PreRendered is true only when WithLazyGate passes through an inner catalog's already-rendered
	// string unchanged (so outer Render does not double-wrap v1 or v2 output), while still
	// appending outer Notes / V1ExtraContent and carrying Meta.
	PreRendered bool

	// V1 holds the exact legacy envelope fields for byte-identical v1 rendering during P0-P4.
	// Never read on the v2 path. Nil only when the caller accepts synthesized v1 rendering
	// (e.g. generic catalog errors). Deleted in P5.
	V1 *ResultOptions
	// V1ExtraContent holds trailing AppendContent blocks from wrappers under v1. Deleted in P5.
	V1ExtraContent []Content
}

// ToolMeta is the runtime in-memory core metadata returned alongside a tool result for
// non-UI program consumers (hooks, tool_smith_bridge, load_tool, transcript_remote).
// Never rendered in v2 model text.
type ToolMeta struct {
	V        int    `json:"v"`                   // always 1
	OK       bool   `json:"ok"`                  // true iff logical call succeeded (false for nonzero_exit!)
	Code     string `json:"code,omitempty"`      // stable error_code or "nonzero_exit"
	Status   Status `json:"status,omitempty"`    // v1 status ("ok","error","invalid_input","forbidden","not_found","blocked","unsupported_encoding")
	ExitCode *int   `json:"exit_code,omitempty"` // exec child exit code (pointer so 0 vs unset is distinct)
	Signal   string `json:"signal,omitempty"`    // exec child signal
	State    string `json:"state,omitempty"`     // run/handle state ("done","running","stopped",...)

	// UI-only fields (§3.3, §5.2): persisted as __agent_meta.tool for the web UI and never
	// rendered in model text under any format.
	Summary          string             `json:"summary,omitempty"`           // one-line human summary
	MS               int64              `json:"ms,omitempty"`                // duration in milliseconds
	Agent            string             `json:"agent,omitempty"`             // subagent profile/agent name
	Transcript       string             `json:"transcript,omitempty"`        // child transcript reference
	CallerTranscript string             `json:"caller_transcript,omitempty"` // caller transcript reference
	Model            string             `json:"model,omitempty"`             // model that ran the work
	Truncated        bool               `json:"truncated,omitempty"`         // the shown text was cut
	Tags             []string           `json:"tags,omitempty"`              // display tags
	Ref              string             `json:"ref,omitempty"`               // referenced record or handle
	RefTranscript    string             `json:"ref_transcript,omitempty"`    // transcript of Ref
	Conversation     *AsyncConversation `json:"conversation,omitempty"`      // async wait release record
}

// AsyncConversation is why an async wait released the conversation (UI-only ToolMeta field).
// Pointers keep 0 distinct from unset.
type AsyncConversation struct {
	Reason      string `json:"reason"`
	Message     string `json:"message,omitempty"`
	ElapsedMS   *int64 `json:"elapsed_ms,omitempty"`
	RemainingMS *int64 `json:"remaining_ms,omitempty"`
}

// Clone returns a copy that shares no memory with m (ExitCode, Tags and Conversation are
// copied), so it can be carried across goroutines and callbacks.
func (m ToolMeta) Clone() ToolMeta {
	if m.ExitCode != nil {
		code := *m.ExitCode
		m.ExitCode = &code
	}
	if m.Tags != nil {
		m.Tags = append([]string(nil), m.Tags...)
	}
	if m.Conversation != nil {
		conversation := *m.Conversation
		if conversation.ElapsedMS != nil {
			elapsed := *conversation.ElapsedMS
			conversation.ElapsedMS = &elapsed
		}
		if conversation.RemainingMS != nil {
			remaining := *conversation.RemainingMS
			conversation.RemainingMS = &remaining
		}
		m.Conversation = &conversation
	}
	return m
}

// Fail constructs an error Result with core ToolMeta initialized.
func Fail(code, msg string, head ...Information) Result {
	return Result{
		Error: code,
		Msg:   msg,
		Head:  head,
		Meta: ToolMeta{
			V:      1,
			OK:     false,
			Code:   code,
			Status: StatusError,
		},
	}
}

// Render formats a Result according to format. Empty format resolves through DefaultResultFormat.
func Render(format ResultFormat, callID string, r Result) (string, error) {
	if format == "" {
		format = DefaultResultFormat
	}
	switch format {
	case ResultFormatV1:
		return renderResultV1(callID, r)
	case ResultFormatV2:
		return renderResultV2(r)
	default:
		return "", fmt.Errorf("unsupported result format %q", format)
	}
}

func renderResultV1(callID string, r Result) (string, error) {
	var (
		text string
		err  error
	)
	switch {
	case r.PreRendered:
		text = r.Body
	case r.V1 != nil:
		opts := *r.V1
		opts.ID = callID
		text, err = RenderToolResult(opts)
		if err != nil {
			return "", err
		}
	default:
		status := r.Meta.Status
		if status == "" {
			if r.Error != "" {
				status = StatusError
			} else {
				status = StatusOK
			}
		}
		summary := r.Msg
		if summary == "" {
			summary = r.Error
		}
		var info []Information
		if r.Error != "" {
			info = make([]Information, 0, 2+len(r.Head))
			info = append(info,
				Information{Key: "error_type", Value: "execution"},
				Information{Key: "error_code", Value: r.Error},
			)
			info = append(info, r.Head...)
		} else {
			info = r.Head
		}
		var content *Content
		if r.Body != "" {
			content = &Content{Text: r.Body, Encoding: r.Enc}
		}
		text, err = RenderToolResult(ResultOptions{
			ID:          callID,
			Status:      status,
			Summary:     summary,
			Information: info,
			Content:     content,
		})
		if err != nil {
			return "", err
		}
	}
	for _, extra := range r.V1ExtraContent {
		text, err = AppendContent(text, extra)
		if err != nil {
			return "", err
		}
	}
	return text, nil
}

func renderResultV2(r Result) (string, error) {
	if r.PreRendered {
		return joinBodyAndNotes(r.Body, r.Notes), nil
	}
	headFields, err := collectV2HeadFields(r)
	if err != nil {
		return "", err
	}
	headJSON, err := marshalV2Head(headFields)
	if err != nil {
		return "", err
	}
	body := joinBodyAndNotes(r.Body, r.Notes)
	if body == "" {
		return string(headJSON) + "\n", nil
	}
	var out strings.Builder
	out.Grow(len(headJSON) + 1 + len(body))
	out.Write(headJSON)
	out.WriteByte('\n')
	out.WriteString(body)
	return out.String(), nil
}

func collectV2HeadFields(r Result) ([]Information, error) {
	var (
		shared    [8]Information
		hasShared [8]bool
		custom    []Information
	)
	if len(r.Head) > 0 {
		seen := make(map[string]struct{}, len(r.Head))
		for _, item := range r.Head {
			switch item.Key {
			case "error", "msg", "retry", "fix", "enc":
				return nil, fmt.Errorf("head key %q conflicts with reserved head field", item.Key)
			}
			if _, exists := seen[item.Key]; exists {
				return nil, fmt.Errorf("duplicate head key %q", item.Key)
			}
			seen[item.Key] = struct{}{}
			if isZeroHeadValue(item.Value) {
				continue
			}
			if idx := sharedHeadKeyIndex(item.Key); idx >= 0 {
				shared[idx] = item
				hasShared[idx] = true
				continue
			}
			custom = append(custom, item)
		}
	}
	if r.Error == "" && len(custom) == 0 && r.Enc != "base64" {
		anyShared := false
		for _, ok := range hasShared {
			if ok {
				anyShared = true
				break
			}
		}
		if !anyShared {
			return nil, nil
		}
	}

	fields := make([]Information, 0, 5+len(r.Head))
	if r.Error != "" {
		fields = append(fields, Information{Key: "error", Value: r.Error})
		if r.Msg != "" {
			fields = append(fields, Information{Key: "msg", Value: r.Msg})
		}
		if r.Retry {
			fields = append(fields, Information{Key: "retry", Value: true})
		}
		if !isZeroHeadValue(r.Fix) {
			fields = append(fields, Information{Key: "fix", Value: r.Fix})
		}
	}
	for i := range shared {
		if hasShared[i] {
			fields = append(fields, shared[i])
		}
	}
	fields = append(fields, custom...)
	if r.Enc == "base64" {
		fields = append(fields, Information{Key: "enc", Value: "base64"})
	}
	return fields, nil
}

func sharedHeadKeyIndex(key string) int {
	switch key {
	case "next":
		return 0
	case "cut":
		return 1
	case "run":
		return 2
	case "exit":
		return 3
	case "signal":
		return 4
	case "pending":
		return 5
	case "user":
		return 6
	case "ignored":
		return 7
	default:
		return -1
	}
}

func marshalV2Head(fields []Information) ([]byte, error) {
	if len(fields) == 0 {
		return []byte("{}"), nil
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	buffer.WriteByte('{')
	for i, field := range fields {
		if i > 0 {
			buffer.WriteByte(',')
		}
		if err := encoder.Encode(field.Key); err != nil {
			return nil, err
		}
		buffer.Truncate(buffer.Len() - 1)
		buffer.WriteByte(':')
		if err := encoder.Encode(field.Value); err != nil {
			return nil, err
		}
		buffer.Truncate(buffer.Len() - 1)
	}
	buffer.WriteByte('}')
	return replaceJSONStringSeparators(buffer.Bytes()), nil
}

func isZeroHeadValue(value any) bool {
	if value == nil {
		return true
	}
	switch v := value.(type) {
	case string:
		return v == ""
	case bool:
		return !v
	case int:
		return v == 0
	case int64:
		return v == 0
	case float64:
		return v == 0
	case json.Number:
		if v == "" || v == "0" {
			return true
		}
		f, err := strconv.ParseFloat(string(v), 64)
		return err == nil && f == 0
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Pointer:
		return rv.IsNil()
	case reflect.String:
		return rv.Len() == 0
	case reflect.Bool:
		return !rv.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return rv.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return rv.Float() == 0
	case reflect.Slice, reflect.Map:
		return rv.Len() == 0
	case reflect.Interface, reflect.Chan, reflect.Func:
		return rv.IsNil()
	default:
		return false
	}
}

// AppendNotes appends non-empty notes to body with blank-line separation matching v2 rendering.
func AppendNotes(body string, notes ...string) string {
	return joinBodyAndNotes(body, notes)
}

func joinBodyAndNotes(body string, notes []string) string {
	if len(notes) == 0 {
		return body
	}
	var b strings.Builder
	wroteNote := false
	for _, note := range notes {
		if note == "" {
			continue
		}
		if !wroteNote {
			if body != "" {
				b.WriteString(body)
				if strings.HasSuffix(body, "\n") {
					b.WriteByte('\n')
				} else {
					b.WriteString("\n\n")
				}
			}
			wroteNote = true
		} else {
			b.WriteString("\n\n")
		}
		b.WriteString(note)
	}
	if !wroteNote {
		return body
	}
	return b.String()
}
