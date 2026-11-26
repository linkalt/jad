package sessionfs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func compileSchema(t *testing.T, name string) *jsonschema.Schema {
	t.Helper()
	schema, err := jsonschema.NewCompiler().Compile(filepath.Join("..", "..", "..", "sample", "schemes", name))
	if err != nil {
		t.Fatalf("%s does not compile: %v", name, err)
	}
	return schema
}

func schemaAccepts(t *testing.T, schema *jsonschema.Schema, text string) bool {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatal(err)
	}
	return schema.Validate(value) == nil
}

// The shared setting shapes (paths, child-process style) are defined once in the schema. The
// schema and the loader must take and refuse the same tool settings, in the toolset file
// and in the inline tools.native block.
func TestNativeToolSchemasAgreeWithTheLoader(t *testing.T) {
	toolset := compileSchema(t, "tools/toolset.schema.json")
	setting := compileSchema(t, "settings/setting.schema.json")
	paths := `{"allow":["a"],"deny":["b"]}`
	child := `"shell":"/bin/sh","login_shell":true,"kill_grace_ms":5,"max_line_chars":100,"stdin_max_bytes":10,"strip_ansi":false,"env":{"A":"1"},"env_deny":["B"],"paths":` + paths
	envFile := filepath.Join(t.TempDir(), "tool_smith.env")
	if err := os.WriteFile(envFile, []byte("A=1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envFileJSON, _ := json.Marshal(envFile)
	toolSmithChild := `"shell":"/bin/sh","login_shell":true,"kill_grace_ms":5,"kill_deadline_ms":5,"drain_after_exit_ms":5,"max_line_chars":100,"stdin_max_bytes":10,"strip_ansi":false,"env_file":` + string(envFileJSON) + `,"env":{"A":"1"},"env_deny":["B"]`
	run := `"timeout_ms":1000,"max_timeout_ms":2000,"kill_process_group":"always","max_bytes":65536,"stdout":{"head_bytes":1,"tail_bytes":1},"stderr":{"head_bytes":1,"tail_bytes":1},"spill":{"enabled":false}`
	cases := []struct {
		name   string
		tool   string
		config string
		ok     bool
	}{
		{"read_image paths", "read_image", `{"paths":` + paths + `,"max_image_bytes":100}`, true},
		{"read_image unknown", "read_image", `{"nope":1}`, false},
		{"exec removed approval", "exec", `{"approval":"ask"}`, false},
		{"exec every bash key", "exec", `{` + child + `,` + run + `,"line_aware":false,"default_lang":"bash","code_max_bytes":10,"result_max_bytes":10,"input_max_bytes":10,"arg_max_bytes":10,"functions_dir":"f","list_max_results":1,"list_max_files":1,"list_header_bytes":1,"function_max_bytes":1}`, true},
		{"exec unknown", "exec", `{"nope":1}`, false},
		{"exec bad type", "exec", `{"timeout_ms":0}`, false},
		{"exec removed spill allow_unreadable", "exec", `{"spill":{"allow_unreadable":true}}`, false},
		{"read_image bad paths", "read_image", `{"paths":3}`, false},
		{"subagent tag limits", "subagent", `{"agents":{},"max_tags":1,"max_tag_chars":1000}`, true},
		{"subagent tags zero", "subagent", `{"agents":{},"max_tags":0}`, false},
		{"subagent tag chars over cap", "subagent", `{"agents":{},"max_tag_chars":1001}`, false},
		{"task every limit key", "task", `{"max_tasks":5,"list_limit":2,"max_list_limit":3,"max_title_chars":10,"max_tags":2,"max_tag_chars":5,"max_storage_bytes":1000,"max_list_bytes":100,"max_batch_ops":50,"max_data_ext_bytes":100,"max_data_ext_depth":4,"max_filter_patterns":3,"max_filter_bytes":64,"storage_dir":"t"}`, true},
		{"task removed max_documents", "task", `{"max_documents":2}`, false},
		{"task removed max_document_chars", "task", `{"max_document_chars":9}`, false},
		{"task data_ext bytes over cap", "task", `{"max_data_ext_bytes":1048577}`, false},
		{"task data_ext depth over cap", "task", `{"max_data_ext_depth":65}`, false},
		{"task filter patterns over cap", "task", `{"max_filter_patterns":129}`, false},
		{"task filter bytes zero", "task", `{"max_filter_bytes":0}`, false},
		{"task max_batch_ops at the cap", "task", `{"max_batch_ops":200}`, true},
		{"task max_batch_ops over the cap", "task", `{"max_batch_ops":201}`, false},
		{"task max_batch_ops zero", "task", `{"max_batch_ops":0}`, false},
		{"task max_batch_ops text", "task", `{"max_batch_ops":"20"}`, false},
		{"task unknown", "task", `{"nope":1}`, false},
		{"removed read", "read", `{}`, false},
		{"removed write", "write", `{}`, false},
		{"removed edit", "edit", `{}`, false},
		{"removed apply_patch", "apply_patch", `{}`, false},
		{"removed notebook", "notebook", `{}`, false},
		{"removed grep", "grep", `{}`, false},
		{"removed glob", "glob", `{}`, false},
		{"removed bash", "bash", `{}`, false},
		{"removed process", "process", `{}`, false},
		{"removed fetch", "fetch", `{}`, false},
		{"decide_systemone keys", "decide_systemone", `{"max_questions":2}`, true},
		{"decide_systemone unknown", "decide_systemone", `{"nope":1}`, false},
		{"profile_message every key", "profile_message", `{"timeout_ms":1000,"result_max_bytes":100}`, true},
		{"profile_message removed deny", "profile_message", `{"deny":[{"to":"local:*/*/dev/a"}]}`, false},
		{"profile_message removed remotes", "profile_message", `{"remotes":["box"]}`, false},
		{"profile_message removed approval", "profile_message", `{"approval":"ask"}`, false},
		{"profile_message unknown", "profile_message", `{"nope":1}`, false},
		{"profile_message old profiles key", "profile_message", `{"profiles":["a"]}`, false},
		{"profile_message no keys", "profile_message", `{}`, true},
		{"profile_message deny not a list", "profile_message", `{"deny_profiles":"a"}`, false},
		{"profile_message deny duplicate", "profile_message", `{"deny_profiles":["dev/a","dev/a"]}`, false},
		{"profile_message deny bare id", "profile_message", `{"deny_profiles":["coder"]}`, false},
		{"profile_message deny bad id", "profile_message", `{"deny_profiles":["a b"]}`, false},
		{"profile_message zero timeout", "profile_message", `{"timeout_ms":0}`, false},
		{"tool_smith every key", "tool_smith", `{` + toolSmithChild + `,` + run + `,"functions_dir":".jad/functions","code_max_bytes":10,"result_max_bytes":10,"nested_result_max_bytes":10,"nested_request_max_bytes":10,"max_nested_calls":5,"max_parallel_calls":2,"list_max_results":3,"list_max_files":4,"list_header_bytes":512,"function_max_bytes":10,"tools":["read_image","lsp"],"interpreter":["node","{file}"]}`, true},
		{"tool_smith no keys", "tool_smith", `{}`, true},
		{"tool_smith unknown", "tool_smith", `{"nope":1}`, false},
		{"tool_smith env_file", "tool_smith", `{"env_file":` + string(envFileJSON) + `}`, true},
		{"tool_smith blank env_file", "tool_smith", `{"env_file":" "}`, false},
		{"tool_smith has no paths", "tool_smith", `{"paths":` + paths + `}`, false},
		{"tool_smith removed approval", "tool_smith", `{"approval":"ask"}`, false},
		{"tool_smith zero code max", "tool_smith", `{"code_max_bytes":0}`, false},
		{"tool_smith zero request max", "tool_smith", `{"nested_request_max_bytes":0}`, false},
		{"tool_smith request max too high", "tool_smith", `{"nested_request_max_bytes":10485761}`, false},
		{"tool_smith parallel too high", "tool_smith", `{"max_parallel_calls":65}`, false},
		{"tool_smith excluded tool", "tool_smith", `{"tools":["exec"]}`, false},
		{"tool_smith removed tool", "tool_smith", `{"tools":["read"]}`, false},
		{"tool_smith duplicate tool", "tool_smith", `{"tools":["lsp","lsp"]}`, false},
		{"tool_smith empty interpreter", "tool_smith", `{"interpreter":[]}`, false},
		{"tool_smith empty functions_dir", "tool_smith", `{"functions_dir":""}`, false},
		{"load_tool no keys", "load_tool", `{}`, true},
		{"load_tool every key", "load_tool", `{"lazy":["web_search","decide_systemone","mcp:docs:search","mcp:docs:*"],"toolset":[],"lazy_summary_bytes":64,"lazy_load_max":3}`, true},
		{"load_tool empty lazy", "load_tool", `{"lazy":[]}`, true},
		{"load_tool empty toolset", "load_tool", `{"toolset":[]}`, true},
		{"load_tool toolset duplicate", "load_tool", `{"toolset":["extra/search","extra/search"]}`, false},
		{"load_tool toolset empty string", "load_tool", `{"toolset":[""]}`, false},
		{"load_tool toolset blank string", "load_tool", `{"toolset":[" "]}`, false},
		{"load_tool toolset not an array", "load_tool", `{"toolset":"extra/search"}`, false},
		{"turn_summary no keys", "turn_summary", `{}`, true},
		{"turn_summary every key", "turn_summary", `{"default_turns":5,"max_turns":50,"max_output_bytes":2048}`, true},
		{"turn_summary unknown", "turn_summary", `{"turns":3}`, false},
		{"turn_summary default zero", "turn_summary", `{"default_turns":0}`, false},
		{"turn_summary default over the maximum", "turn_summary", `{"default_turns":1001}`, false},
		{"turn_summary max zero", "turn_summary", `{"max_turns":0}`, false},
		{"turn_summary max over the maximum", "turn_summary", `{"max_turns":1001}`, false},
		{"turn_summary bytes below the minimum", "turn_summary", `{"max_output_bytes":1023}`, false},
		{"turn_summary bytes at the maximum", "turn_summary", `{"max_output_bytes":10485760}`, true},
		{"turn_summary bytes over the maximum", "turn_summary", `{"max_output_bytes":10485761}`, false},
		{"turn_summary text", "turn_summary", `{"max_turns":"5"}`, false},
		{"load_tool unknown", "load_tool", `{"nope":1}`, false},
		{"load_tool lazy native tool", "load_tool", `{"lazy":["exec"]}`, false},
		{"load_tool lazy itself", "load_tool", `{"lazy":["load_tool"]}`, false},
		{"load_tool lazy duplicate", "load_tool", `{"lazy":["web_search","web_search"]}`, false},
		{"load_tool lazy bad entry", "load_tool", `{"lazy":["mcp:docs"]}`, false},
		{"load_tool lazy whitespace", "load_tool", `{"lazy":["mcp:docs:a b"]}`, false},
		{"load_tool lazy not a list", "load_tool", `{"lazy":"web_search"}`, false},
		{"load_tool summary at the minimum", "load_tool", `{"lazy_summary_bytes":1}`, true},
		{"load_tool summary at the maximum", "load_tool", `{"lazy_summary_bytes":4096}`, true},
		{"load_tool summary zero", "load_tool", `{"lazy_summary_bytes":0}`, false},
		{"load_tool summary over the maximum", "load_tool", `{"lazy_summary_bytes":4097}`, false},
		{"load_tool summary text", "load_tool", `{"lazy_summary_bytes":"256"}`, false},
		{"load_tool load max at the maximum", "load_tool", `{"lazy_load_max":100}`, true},
		{"load_tool load max zero", "load_tool", `{"lazy_load_max":0}`, false},
		{"load_tool load max over the maximum", "load_tool", `{"lazy_load_max":101}`, false},
		{"code_context max_list_bytes at minimum", "code_context", `{"max_list_bytes":1}`, true},
		{"code_context max_list_bytes at maximum", "code_context", `{"max_list_bytes":10485760}`, true},
		{"code_context max_list_bytes zero", "code_context", `{"max_list_bytes":0}`, false},
		{"code_context max_list_bytes over maximum", "code_context", `{"max_list_bytes":10485761}`, false},
		{"code_context max_list_bytes string", "code_context", `{"max_list_bytes":"16384"}`, false},
		{"code_context max_list_bytes boolean", "code_context", `{"max_list_bytes":true}`, false},
		{"code_context max_list_bytes fractional", "code_context", `{"max_list_bytes":1.5}`, false},
		{"exec runner lang_mismatch_exit_codes null", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":null}}}`, true},
		{"exec runner lang_mismatch_exit_codes empty", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":[]}}}`, true},
		{"exec runner lang_mismatch_exit_codes bounds", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":[1,255]}}}`, true},
		{"exec runner lang_mismatch_exit_codes not array", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":"2"}}}`, false},
		{"exec runner lang_mismatch_exit_codes string item", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":["2"]}}}`, false},
		{"exec runner lang_mismatch_exit_codes fraction item", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":[1.5]}}}`, false},
		{"exec runner lang_mismatch_exit_codes bool item", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":[true]}}}`, false},
		{"exec runner lang_mismatch_exit_codes null item", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":[null]}}}`, false},
		{"exec runner lang_mismatch_exit_codes zero", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":[0]}}}`, false},
		{"exec runner lang_mismatch_exit_codes negative", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":[-1]}}}`, false},
		{"exec runner lang_mismatch_exit_codes over 255", "exec", `{"runners":{"x":{"argv":["x","{code}"],"lang_mismatch_exit_codes":[256]}}}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var config map[string]any
			if err := json.Unmarshal([]byte(tc.config), &config); err != nil {
				t.Fatal(err)
			}
			node := "native"
			if slices.Contains([]string{"decide_systemone", "read_image", "code_context", "skill", "task", "records", "request_draft", "turn_summary"}, tc.tool) {
				node = "extension"
			}
			text := `{"` + node + `":{"` + tc.tool + `":` + tc.config + `}}`
			if got := schemaAccepts(t, toolset, `{"schema_version":1,`+text[1:]); got != tc.ok {
				t.Errorf("toolset.schema.json accepts = %v, want %v", got, tc.ok)
			}
			if got := schemaAccepts(t, setting, `{"tools":`+text+`}`); got != tc.ok {
				t.Errorf("setting.schema.json accepts = %v, want %v", got, tc.ok)
			}
			settings := nativeTools(map[string]any{tc.tool: config})
			if node == "extension" {
				settings = map[string]any{"tools": map[string]any{"native": map[string]any{}, "extension": map[string]any{tc.tool: config}}}
			}
			_, err := loadSetting(t, settings)
			if (err == nil) != tc.ok {
				t.Errorf("loader accepts = %v, want %v (err: %v)", err == nil, tc.ok, err)
			}
		})
	}
}

// The toolset schema takes its native tool block from setting.schema.json by reference, so
// the tool settings are written once. The schema lists the same keys for exec as the loader
// accepts, so a key added to one is caught in the other.
func TestExecAndReadImageSchemaKeysMatchTheLoader(t *testing.T) {
	setting := readSchemaJSON(t, "settings/setting.schema.json")
	defs, _ := setting["$defs"].(map[string]any)
	nativeBlock := setting["properties"].(map[string]any)["tools"].(map[string]any)["properties"].(map[string]any)["native"].(map[string]any)
	native := nativeBlock["properties"].(map[string]any)

	toolsetNative := readSchemaJSON(t, "tools/toolset.schema.json")["properties"].(map[string]any)["native"].(map[string]any)
	if ref := toolsetNative["$ref"]; ref != "../settings/setting.schema.json#/properties/tools/properties/native" {
		t.Errorf("toolset.schema.json native $ref = %v, want the tools.native block of setting.schema.json", ref)
	}
	if _, copied := toolsetNative["properties"]; copied {
		t.Error("toolset.schema.json native must reference setting.schema.json, not repeat the tool settings")
	}

	extensionBlock := setting["properties"].(map[string]any)["tools"].(map[string]any)["properties"].(map[string]any)["extension"].(map[string]any)["properties"].(map[string]any)
	decideSystemoneKeys := flattenSchemaKeys(extensionBlock["decide_systemone"].(map[string]any), defs)
	sort.Strings(decideSystemoneKeys)
	wantDecideSystemone := append([]string(nil), extensionDecideSystemoneKeys...)
	sort.Strings(wantDecideSystemone)
	if strings.Join(decideSystemoneKeys, ",") != strings.Join(wantDecideSystemone, ",") {
		t.Errorf("decide_systemone schema keys\n  %v\nloader accepts\n  %v", decideSystemoneKeys, wantDecideSystemone)
	}
	for tool, want := range map[string][]string{"exec": nativeExecKeys, "load_tool": nativeLoadToolKeys, "profile_message": nativeProfileMessageKeys, "tool_smith": nativeToolSmithKeys} {
		got := flattenSchemaKeys(native[tool].(map[string]any), defs)
		sort.Strings(got)
		want = append([]string(nil), want...)
		sort.Strings(want)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s schema keys\n  %v\nloader accepts\n  %v", tool, got, want)
		}
	}
	// The transcript and transcripts keys are written in the extension block; the key lists
	// are the ones the shared readers accept.
	for tool, want := range map[string][]string{"transcripts": nativeTranscriptsKeys, "read_image": nativeReadImageKeys, "code_context": nativeCodeContextKeys, "skill": nativeSkillKeys, "turn_summary": nativeTurnSummaryKeys} {
		got := flattenSchemaKeys(extensionBlock[tool].(map[string]any), defs)
		sort.Strings(got)
		want = append([]string(nil), want...)
		sort.Strings(want)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("extension %s schema keys\n  %v\nloader accepts\n  %v", tool, got, want)
		}
	}
}

func readSchemaJSON(t *testing.T, name string) map[string]any {
	t.Helper()
	var value map[string]any
	readJSONFile(t, filepath.Join("..", "..", "..", "sample", "schemes", name), &value)
	return value
}

func flattenSchemaKeys(node map[string]any, defs map[string]any) []string {
	seen := map[string]bool{}
	var walk func(map[string]any)
	walk = func(n map[string]any) {
		if props, ok := n["properties"].(map[string]any); ok {
			for key := range props {
				seen[key] = true
			}
		}
		if all, ok := n["allOf"].([]any); ok {
			for _, item := range all {
				ref, _ := item.(map[string]any)["$ref"].(string)
				if def, ok := defs[ref[strings.LastIndex(ref, "/")+1:]].(map[string]any); ok {
					walk(def)
				}
			}
		}
	}
	walk(node)
	out := make([]string, 0, len(seen))
	for key := range seen {
		out = append(out, key)
	}
	return out
}
