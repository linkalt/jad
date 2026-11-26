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
	b.WriteString("  Default page size is 100 parts (max_list_entries): narrow with part, search, turn_part (for example {\"turn_part\":[\"3\"]}) or get_part.\n")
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
	b.WriteString("  Head keys: holds (\"N-M\" turn range of the files), profile (another profile's canonical address), subagent (the run id read), span (\"from-to/total\" bytes of a multi-page get_part), missing (get_part addresses not found), next ({\"cursor\":...} when more remain; pass it alone), ignored (arguments without effect), cut (true when the body was cut to the response limit).\n")
	b.WriteString("\nBody grammar (v3):\n")
	b.WriteString("  list: <turn.part> <kind>...: <text>; turn.part is 1-based (3.2 = part 2 of turn 3); a part is not a messages.jsonl step\n")
	b.WriteString("    user|assistant|reasoning:  \"<id> user: <text cut at the tail>\"\n")
	b.WriteString("    tool call:                 \"<id> tool_call <tool>: <args-compact-json, each value cut in the middle>\"\n")
	b.WriteString("    tool result:               \"<id> tool_result <tool> (<ok|error>): <text cut in the middle>\"\n")
	b.WriteString("    marker:                    \"<id> marker: <text>\"\n")
	b.WriteString("    notices:                   \"[truncated at head: older parts omitted; use cursor]\" and \"--- source: <backup|default> ---\" (a page spanning both files)\n")
	b.WriteString("  get_part: \"== <id> <kind> ...\" blocks with the whole raw text, paged by next\n")
	b.WriteString("  notes: first page = newest parts, each page oldest-first, next goes older; no source = backup then default.\n")
	b.WriteString("\nSandbox, selectors and exit codes:\n")
	b.WriteString("  tools.extension.profile_transcript allow_* switches do not apply here: the OS sandbox decides what files are readable.\n")
	b.WriteString("  source file://<path> is always allowed for any sandbox-readable transcript and ignores profile and subagent; relative paths resolve against $JAD_WORKSPACE_DIR (else cwd). Use an absolute path for files outside the workspace.\n")
	b.WriteString("  context_unavailable (exit 1, use: extension.profile_transcript): emitted when JAD_MESSAGES_FILE (own read, default or a tag such as test) or JAD_MESSAGES_BACKUP_FILE (source:\"backup\") is unset/hidden, or JAD_SUBAGENTS_STATE_DIR (a subagent read: subagent:\"sub_...\", or a cursor of one) is unset/hidden, or for any other local profile address (<cat>/<name>, <session>/<cat>/<name>, <ws>/<session>/<cat>/<name>, local:...).\n")
	b.WriteString("  remote_unavailable_in_exec (exit 1, use: extension.profile_transcript): emitted for remote: profiles and remote cursors.\n")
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
