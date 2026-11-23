package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

type execSchemaProperty struct {
	name        string
	Type        string   `json:"type"`
	Description string   `json:"description"`
	Enum        []string `json:"enum"`
	Items       *struct {
		Type string `json:"type"`
	} `json:"items"`
}

func writeExecHelp(kind execTranscriptKind, stdout io.Writer) error {
	tool, err := newExecTranscriptToolWithEnv(kind, func(string) string { return "" })
	if err != nil {
		return &exitError{code: exitFailed, err: err}
	}
	props, err := execSchemaProperties(tool.Definition.InputSchema)
	if err != nil {
		return &exitError{code: exitFailed, err: err}
	}
	text := formatExecHelp(kind, tool.Definition.Description, props)
	if _, err := io.WriteString(stdout, text); err != nil {
		return &exitError{code: exitFailed, err: fmt.Errorf("write the output: %w", err)}
	}
	return nil
}

func formatExecHelp(kind execTranscriptKind, description string, props []execSchemaProperty) string {
	var b strings.Builder
	fmt.Fprintf(&b, "usage: jad transcript %s [<json>]   (pass one JSON object as an argument or on stdin)\n", kind.name)
	if description != "" {
		fmt.Fprintf(&b, "\n%s\n", description)
	}
	b.WriteString("\nInput:\n")
	b.WriteString("  Pass one JSON object as the single positional argument or on stdin, never both; no input defaults to {}.\n")
	b.WriteString("  Stdin is read whenever it is not a terminal; a caller holding stdin open blocks the command, so pass JSON as an argument or use </dev/null.\n")
	if kind == execRead {
		b.WriteString("  Default page size is 100 steps (max_list_entries): bound reads with turns:\"-N\" (for example {\"turns\":\"-5\"}) and role/tool/search filters.\n")
	} else {
		b.WriteString("  Default listing (empty path {}) lists your own profile's sub-agent runs, newest first (default limit 50, cap 500): bound with limit, status and filters.\n")
	}
	b.WriteString("\nArguments (from the tool schema):\n")
	for _, prop := range props {
		typ := prop.Type
		if typ == "array" && prop.Items != nil && prop.Items.Type != "" {
			typ = "array of " + prop.Items.Type
		}
		if len(prop.Enum) > 0 {
			typ += " (" + strings.Join(prop.Enum, "|") + ")"
		}
		fmt.Fprintf(&b, "  %s (%s)\n    %s\n", prop.name, typ, prop.Description)
	}
	b.WriteString("\nOutput (head + body):\n")
	b.WriteString("  Line 1 is always a compact JSON head object ({} when empty); lines 2+ are the raw, unescaped body (empty on errors or no matches).\n")
	b.WriteString("  next holds the complete request object to continue paging.\n")
	if kind == execRead {
		b.WriteString("  Index head keys: holds (\"N-M\" turn range), next, older ({\"source\":\"backup\"} when earlier turns may be in backup), cut (true on safety preview cut).\n")
		b.WriteString("  Detail head keys: span (\"from-to/total\" bytes, only when multi-page), next.\n")
		b.WriteString("\nBody grammar (v2):\n")
		b.WriteString("  index: <turn.step> <kind-part> <rest>\n")
		b.WriteString("    user|assistant:  \"<id> user: <preview>\"         \"<id> assistant: <preview>\"\n")
		b.WriteString("    other message:   \"<id> <role>: <preview>\"\n")
		b.WriteString("    call:            \"<id> call <tool> <ok|error|no-result>[ <n>B] <args-compact-json>\"   (B iff status != no-result)\n")
		b.WriteString("    orphan result:   \"<id> result [<call_id>] <ok|error> <n>B without its call\"\n")
		b.WriteString("    marker:          \"<id> [<marker text>]\"\n")
		b.WriteString("  detail: \"== <id> <kind> ...\" blocks with raw unescaped text\n")
		b.WriteString("  notes: N.0 opens turn N; missing step numbers are reasoning (part:\"reasoning\" reads it);\n")
		b.WriteString("         first page = newest steps, each page oldest-first, next goes older; no-result != still running.\n")
	} else {
		b.WriteString("  Head keys: next (cursor plus limit if given), warn (array of hidden:<n> / skipped:<n>).\n")
		b.WriteString("\nBody grammar (v2):\n")
		b.WriteString("  runs: <path> <status> <size> <active> <call> <agent>\n")
		b.WriteString("    path:   transcript selector (subagent:<run id>)\n")
		b.WriteString("    status: queued | running | done | failed | timed_out | stopped | lost\n")
		b.WriteString("    size:   <n>B | missing | unreadable | - (no transcript yet)\n")
		b.WriteString("    active: UTC RFC3339 mtime (or ended/started fallback)\n")
		b.WriteString("    call:   parent call id, or -\n")
		b.WriteString("    agent:  agent name (rest of line; may contain spaces)\n")
		b.WriteString("  notes: ordered by activity descending, then key.\n")
	}
	b.WriteString("\nSandbox, selectors and exit codes:\n")
	b.WriteString("  tools.extension.transcript(s).allow_* switches do not apply here: the OS sandbox decides what files are readable.\n")
	if kind == execRead {
		b.WriteString("  path:<file> is always allowed for any sandbox-readable transcript; relative paths resolve against $JAD_WORKSPACE_DIR (else cwd). Use an absolute path for files outside the workspace.\n")
		b.WriteString("  context_unavailable (exit 1, use: extension.transcript): emitted when JAD_MESSAGES_FILE (own read), JAD_MESSAGES_BACKUP_FILE (source:\"backup\"), or JAD_SUBAGENTS_DIR (own subagent:<id>) is unset/hidden, or for any other local profile address (<cat>/<name>, <session>/<cat>/<name>, <ws>/<session>/<cat>/<name>, local:...) and subagent:<profile address>/<run id> selectors.\n")
		b.WriteString("  remote_unavailable_in_exec (exit 1, use: extension.transcript): emitted for remote: selectors and remote cursors.\n")
	} else {
		b.WriteString("  context_unavailable (exit 1, use: extension.transcripts): emitted when JAD_SUBAGENTS_DIR is unset/hidden (default {} or own runs), or for sessions and any local address (<cat>/<name>, <session>/<cat>/<name>, local:<ws>[/<session>], ...) other than your own.\n")
		b.WriteString("  remote_unavailable_in_exec (exit 1, use: extension.transcripts): emitted for remote: selectors and remote cursors.\n")
	}
	b.WriteString("  Exit codes: 0 ok (including empty body); 1 tool error, context_unavailable or remote_unavailable_in_exec; 2 usage or validation error (head on stdout).\n")
	return b.String()
}

func execSchemaProperties(raw json.RawMessage) ([]execSchemaProperty, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("input schema is not a JSON object")
	}
	for dec.More() {
		keyToken, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := keyToken.(string)
		if key != "properties" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		open, err := dec.Token()
		if err != nil || open != json.Delim('{') {
			return nil, fmt.Errorf("schema properties is not a JSON object")
		}
		var props []execSchemaProperty
		for dec.More() {
			nameToken, err := dec.Token()
			if err != nil {
				return nil, err
			}
			name, _ := nameToken.(string)
			var prop execSchemaProperty
			if err := dec.Decode(&prop); err != nil {
				return nil, err
			}
			prop.name = name
			props = append(props, prop)
		}
		return props, nil
	}
	return nil, fmt.Errorf("input schema has no properties")
}
