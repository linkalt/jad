package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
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

// ExecutionErrorResult builds an error Result with {"error": code} and core ToolMeta.
func ExecutionErrorResult(_ string, status Status, code, _ string, _ ...Information) Result {
	return Result{
		Error: code,
		Meta: ToolMeta{
			V:      1,
			OK:     false,
			Code:   code,
			Status: status,
		},
	}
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

// Result is the structured result returned by ExecuteResult tools.
// Model-visible fields: Error, Msg, Retry, Fix, Head, Body, Enc, Notes.
// Runtime meta-only field (never rendered in model text): Meta.
type Result struct {
	Error string        // "" = success; otherwise stable snake_case error code (model-visible)
	Msg   string        // agent-actionable detail only when Error alone is insufficient (model-visible)
	Retry bool          // true when retrying the same call may succeed (model-visible)
	Fix   any           // optional corrected argument hint (e.g. {"allowed":[...]}) (model-visible)
	Head  []Information // ordered extra head fields (omitted when zero/empty; shared keys preferred) (model-visible)
	Body  string        // raw UTF-8 text (or base64 if Enc == "base64") (model-visible)
	Enc   string        // "" (utf8) or "base64" (model-visible)
	Notes []string      // wrapper-appended agent reports (post_edit, post_tool, shell_changes) (model-visible)
	Meta  ToolMeta      // runtime non-UI core metadata; never rendered in model text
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

// Render formats a Result as a single-line JSON head followed by the body and notes.
func Render(r Result) (string, error) {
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
