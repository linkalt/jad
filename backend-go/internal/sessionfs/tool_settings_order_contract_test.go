package sessionfs

import (
	"encoding/json"
	"maps"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

type contractPeelStep struct {
	namespace string
	name      string
	wantErr   string
}

// Ordered per trace §3 / session.go: 16 early sections, then async.
// Expected error strings were captured literally from pre-change code at commit fefa6244.
var contractPeelOrder = []contractPeelStep{
	{
		namespace: "native",
		name:      "read_image",
		wantErr:   "tools.native.read_image.unknown_setting_key is not supported; supported keys are max_image_bytes, paths",
	},
	{
		namespace: "extension",
		name:      "lsp",
		wantErr:   "tools.extension.lsp.unknown_setting_key is not supported; supported keys are diagnostics_wait_ms, idle_shutdown_ms, max_file_bytes, max_results, paths, request_timeout_ms, servers",
	},
	{
		namespace: "extension",
		name:      "web_search",
		wantErr:   "tools.extension.web_search.unknown_setting_key is not supported",
	},
	{
		namespace: "native",
		name:      "exec",
		wantErr:   "tools.native.exec.unknown_setting_key is not supported; supported keys are arg_max_bytes, code_max_bytes, default_lang, drain_after_exit_ms, env, env_deny, env_file, function_max_bytes, functions_dir, input_max_bytes, kill_children_on_run_end, kill_deadline_ms, kill_grace_ms, kill_process_group, line_aware, list_header_bytes, list_max_files, list_max_results, login_shell, max_bytes, max_line_chars, max_timeout_ms, paths, result_max_bytes, runners, shell, spill, standby_idle_ms, standby_max, standby_pool, stderr, stdin_max_bytes, stdout, strip_ansi, timeout_ms",
	},
	{
		namespace: "native",
		name:      "task",
		wantErr:   "tools.native.task.unknown_setting_key is not supported",
	},
	{
		namespace: "native",
		name:      "code_context",
		wantErr:   "tools.native.code_context.unknown_setting_key is not supported; supported keys are default_priority, max_batch_items, max_description_chars, max_entries, max_file_bytes, max_find_results, max_list_bytes, max_output_bytes, max_range_lines, max_scan_tasks, max_storage_bytes, paths, relocate, storage_dir",
	},
	{
		namespace: "native",
		name:      "records",
		wantErr:   "tools.native.records.unknown_setting_key is not supported",
	},
	{
		namespace: "native",
		name:      "request_draft",
		wantErr:   "tools.native.request_draft.unknown_setting_key is not supported",
	},
	{
		namespace: "native",
		name:      "skill",
		wantErr:   "tools.native.skill.unknown_setting_key is not supported; supported keys are max_bytes",
	},
	{
		namespace: "extension",
		name:      "decide_systemone",
		wantErr:   "tools.extension.decide_systemone.unknown_setting_key is not supported; supported keys are api_key_env, base_url, long_context, max_input_bytes, max_questions, max_response_bytes, model, path, timeout_ms",
	},
	{
		namespace: "native",
		name:      "subagent",
		wantErr:   "tools.native.subagent.unknown_setting_key is not supported; supported keys are agents, agents_dir, agents_dir_missing_ok, agents_dir_override, background_writers, changed_files_max, default_block_ms, delete_transcripts, deny_agents, keep_finished, list_max_bytes, max_background_writers, max_concurrent, max_depth, max_queued, max_runs_per_root, max_runs_per_session, max_tag_chars, max_tags, model_choice, persist_runs, remote_timeout_ms, remotes, result_max_bytes, sandbox_choice, statecontext, storage_dir, worktree",
	},
	{
		namespace: "native",
		name:      "profile_message",
		wantErr:   "tools.native.profile_message.unknown_setting_key is not supported; supported keys are busy_wait_ms, context_trigger, default_block_ms, deny, max_chain, max_queued_per_profile, model_choice, remotes, result_max_bytes, sandbox_choice, timeout_ms, wait_controls",
	},
	{
		namespace: "native",
		name:      "tool_smith",
		wantErr:   "tools.native.tool_smith.unknown_setting_key is not supported; supported keys are code_max_bytes, drain_after_exit_ms, env, env_deny, env_file, function_max_bytes, functions_dir, interpreter, kill_children_on_run_end, kill_deadline_ms, kill_grace_ms, kill_process_group, list_header_bytes, list_max_files, list_max_results, login_shell, max_bytes, max_line_chars, max_nested_calls, max_parallel_calls, max_timeout_ms, nested_request_max_bytes, nested_result_max_bytes, result_max_bytes, shell, spill, standby_idle_ms, standby_max, standby_pool, stderr, stdin_max_bytes, stdout, strip_ansi, timeout_ms, tools",
	},
	{
		namespace: "extension",
		name:      "transcript",
		wantErr:   "tools.extension.transcript.unknown_setting_key is not supported; supported keys are allow_children, allow_other_profiles, allow_other_reasoning, allow_other_sessions, allow_path, allow_remote, index_cache_entries, line_max_bytes, max_detail_bytes, max_list_entries, preview_bytes, remotes, response_max_bytes, scan_max_bytes, suggest_max, timeout_ms, value_bytes",
	},
	{
		namespace: "extension",
		name:      "transcripts",
		wantErr:   "tools.extension.transcripts.unknown_setting_key is not supported; supported keys are allow_children, allow_other_profiles, allow_other_sessions, allow_remote, max_entries, remotes, scan_max_entries, timeout_ms",
	},
	{
		namespace: "native",
		name:      "load_tool",
		wantErr:   "tools.native.load_tool.unknown_setting_key is not supported; supported keys are lazy, lazy_load_max, lazy_summary_bytes, toolset",
	},
	{
		namespace: "native",
		name:      "turn_summary",
		wantErr:   "tools.native.turn_summary.unknown_setting_key is not supported; supported keys are default_turns, max_output_bytes, max_turns",
	},
	{
		namespace: "native",
		name:      "async",
		wantErr:   "tools.native.async.unknown_setting_key is not supported; supported keys are default_block_ms, default_wait_ms, index_flush_ms, keep_finished, latest_bytes, latest_lines, latest_scan_max_bytes, latest_total_bytes, latest_value_bytes, list_default_limit, list_max_limit, max_block_ms, max_handles, max_handles_total, max_wait_ms, min_block_ms, peer_check_ms, response_max_bytes, retention_days, sse_max_ids, status_summary_max_bytes, stop_wait_ms, summary_max_bytes, unread_max, unread_ttl_days, wait_max_signals, waiting_conversation",
	},
}

func invalidPeelSections() (map[string]json.RawMessage, map[string]json.RawMessage) {
	native := make(map[string]json.RawMessage, 16)
	extension := make(map[string]json.RawMessage, 2)
	invalid := json.RawMessage(`{"unknown_setting_key":1}`)
	for _, step := range contractPeelOrder {
		if step.namespace == "native" {
			native[step.name] = invalid
		} else {
			extension[step.name] = invalid
		}
	}
	return native, extension
}

func minimalValidEarlySections() (map[string]json.RawMessage, map[string]json.RawMessage) {
	native := map[string]json.RawMessage{
		"read_image":      json.RawMessage(`{}`),
		"exec":            json.RawMessage(`{}`),
		"task":            json.RawMessage(`{}`),
		"code_context":    json.RawMessage(`{}`),
		"records":         json.RawMessage(`{}`),
		"request_draft":   json.RawMessage(`{}`),
		"skill":           json.RawMessage(`{}`),
		"subagent":        json.RawMessage(`{"agents":{}}`),
		"profile_message": json.RawMessage(`{}`),
		"tool_smith":      json.RawMessage(`{}`),
		"load_tool":       json.RawMessage(`{}`),
		"turn_summary":    json.RawMessage(`{}`),
	}
	extension := map[string]json.RawMessage{
		"lsp":              json.RawMessage(`{"servers":{"go":{"command":["gopls"],"extensions":[".go"],"language_id":"go"}}}`),
		"web_search":       json.RawMessage(`{"provider":"brave"}`),
		"decide_systemone": json.RawMessage(`{}`),
		"transcript":       json.RawMessage(`{}`),
		"transcripts":      json.RawMessage(`{}`),
	}
	return native, extension
}

func marshalToolsetSections(t *testing.T, native, extension map[string]json.RawMessage) string {
	t.Helper()
	doc := map[string]any{
		"native": maps.Clone(native),
	}
	if len(extension) > 0 {
		doc["extension"] = maps.Clone(extension)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestToolSettingsPeelOrderLayoutSession(t *testing.T) {
	native, extension := invalidPeelSections()
	for i, step := range contractPeelOrder {
		raw := marshalToolsetSections(t, native, extension)
		location, fixture := layoutLocation(t, layouttest.Spec{ToolsetRaw: raw})
		_, err := LoadSessionSettings(location, "", "")
		want := fixture.SessionFile + ": " + step.wantErr
		if err == nil || err.Error() != want {
			t.Fatalf("peel step %d (%s.%s):\n got: %v\nwant: %s", i, step.namespace, step.name, err, want)
		}
		if step.namespace == "native" {
			delete(native, step.name)
		} else {
			delete(extension, step.name)
		}
	}
	raw := marshalToolsetSections(t, native, extension)
	location, _ := layoutLocation(t, layouttest.Spec{ToolsetRaw: raw})
	if _, err := LoadSessionSettings(location, "", ""); err != nil {
		t.Fatalf("after peeling all 18 sections: unexpected error %v", err)
	}
}

func TestToolSettingsPeelOrderValidateLayoutToolset(t *testing.T) {
	fixture := layouttest.Write(t, layouttest.Spec{})
	loaded, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	location, err := Resolve(loaded.Roots, fixture.SessionID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	const toolsetPath = "tools/check.json"

	native, extension := invalidPeelSections()
	for i, step := range contractPeelOrder {
		err := validateLayoutToolset(*location.Root.Layout, loaded.Roots, toolsetPath, layoutToolsetFile{
			SchemaVersion: 1,
			Native:        maps.Clone(native),
			Extension:     maps.Clone(extension),
		})
		want := toolsetPath + ": " + step.wantErr
		if err == nil || err.Error() != want {
			t.Fatalf("validateLayoutToolset peel step %d (%s.%s):\n got: %v\nwant: %s", i, step.namespace, step.name, err, want)
		}
		if step.namespace == "native" {
			delete(native, step.name)
		} else {
			delete(extension, step.name)
		}
	}
	if err := validateLayoutToolset(*location.Root.Layout, loaded.Roots, toolsetPath, layoutToolsetFile{
		SchemaVersion: 1,
		Native:        native,
		Extension:     extension,
	}); err != nil {
		t.Fatalf("validateLayoutToolset after peeling all 18 sections: unexpected error %v", err)
	}
}

func TestToolSettingsStageOrderLayoutSession(t *testing.T) {
	t.Run("subagent without async precedes statecontext error", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		delete(native, "tool_smith")
		raw := marshalToolsetSections(t, native, extension)
		location, fixture := layoutLocation(t, layouttest.Spec{
			ToolsetRaw:  raw,
			RawSettings: map[string]json.RawMessage{"statecontext": json.RawMessage(`{"enabled":true,"triggers":{}}`)},
		})
		_, err := LoadSessionSettings(location, "", "")
		want := fixture.SessionFile + ": tools.native.subagent needs tools.native.async to collect, list and stop its handles"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("tool_smith without async precedes statecontext error", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		delete(native, "subagent")
		raw := marshalToolsetSections(t, native, extension)
		location, fixture := layoutLocation(t, layouttest.Spec{
			ToolsetRaw:  raw,
			RawSettings: map[string]json.RawMessage{"statecontext": json.RawMessage(`{"enabled":true,"triggers":{}}`)},
		})
		_, err := LoadSessionSettings(location, "", "")
		want := fixture.SessionFile + ": tools.native.tool_smith needs tools.native.async to collect, list and stop its handles"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("last early section error precedes async needs-check", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		delete(native, "tool_smith")
		native["load_tool"] = json.RawMessage(`{"unknown_setting_key":1}`)
		raw := marshalToolsetSections(t, native, extension)
		location, fixture := layoutLocation(t, layouttest.Spec{ToolsetRaw: raw})
		_, err := LoadSessionSettings(location, "", "")
		want := fixture.SessionFile + ": tools.native.load_tool.unknown_setting_key is not supported; supported keys are lazy, lazy_load_max, lazy_summary_bytes, toolset"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("async parse error precedes statecontext error", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		native["async"] = json.RawMessage(`{"unknown_setting_key":1}`)
		raw := marshalToolsetSections(t, native, extension)
		location, fixture := layoutLocation(t, layouttest.Spec{
			ToolsetRaw:  raw,
			RawSettings: map[string]json.RawMessage{"statecontext": json.RawMessage(`{"enabled":true,"triggers":{}}`)},
		})
		_, err := LoadSessionSettings(location, "", "")
		want := fixture.SessionFile + ": " + contractPeelOrder[len(contractPeelOrder)-1].wantErr
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("statecontext error runs after valid async", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		native["async"] = json.RawMessage(`{}`)
		raw := marshalToolsetSections(t, native, extension)
		location, fixture := layoutLocation(t, layouttest.Spec{
			ToolsetRaw:  raw,
			RawSettings: map[string]json.RawMessage{"statecontext": json.RawMessage(`{"enabled":true,"triggers":{}}`)},
		})
		_, err := LoadSessionSettings(location, "", "")
		want := fixture.SessionFile + ": statecontext.triggers must not be empty when statecontext is enabled"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("statecontext async provider check runs after async", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		delete(native, "subagent")
		delete(native, "tool_smith")
		raw := marshalToolsetSections(t, native, extension)
		location, fixture := layoutLocation(t, layouttest.Spec{
			ToolsetRaw:  raw,
			RawSettings: map[string]json.RawMessage{"statecontext": json.RawMessage(`{"enabled":true,"triggers":{"compaction":{"tools":["async"]}}}`)},
		})
		_, err := LoadSessionSettings(location, "", "")
		want := fixture.SessionFile + ": statecontext provider async (trigger compaction) requires tools.native.async"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("all 16 early sections plus async and statecontext valid", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		native["async"] = json.RawMessage(`{}`)
		raw := marshalToolsetSections(t, native, extension)
		location, _ := layoutLocation(t, layouttest.Spec{
			ToolsetRaw:  raw,
			RawSettings: map[string]json.RawMessage{"statecontext": json.RawMessage(`{"enabled":true,"triggers":{"compaction":{"tools":["async","task","subagent"]}}}`)},
		})
		if _, err := LoadSessionSettings(location, "", ""); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestToolSettingsStageOrderValidateLayoutToolset(t *testing.T) {
	fixture := layouttest.Write(t, layouttest.Spec{})
	loaded, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	location, err := Resolve(loaded.Roots, fixture.SessionID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	const toolsetPath = "tools/check.json"

	t.Run("last early section error precedes async needs-check", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		delete(native, "tool_smith")
		native["load_tool"] = json.RawMessage(`{"unknown_setting_key":1}`)
		err := validateLayoutToolset(*location.Root.Layout, loaded.Roots, toolsetPath, layoutToolsetFile{
			SchemaVersion: 1,
			Native:        native,
			Extension:     extension,
		})
		want := toolsetPath + ": tools.native.load_tool.unknown_setting_key is not supported; supported keys are lazy, lazy_load_max, lazy_summary_bytes, toolset"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("subagent without async fails after all parses", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		delete(native, "tool_smith")
		err := validateLayoutToolset(*location.Root.Layout, loaded.Roots, toolsetPath, layoutToolsetFile{
			SchemaVersion: 1,
			Native:        native,
			Extension:     extension,
		})
		want := toolsetPath + ": tools.native.subagent needs tools.native.async to collect, list and stop its handles"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("tool_smith without async fails after all parses", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		delete(native, "subagent")
		err := validateLayoutToolset(*location.Root.Layout, loaded.Roots, toolsetPath, layoutToolsetFile{
			SchemaVersion: 1,
			Native:        native,
			Extension:     extension,
		})
		want := toolsetPath + ": tools.native.tool_smith needs tools.native.async to collect, list and stop its handles"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("all 16 early sections plus async valid", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		native["async"] = json.RawMessage(`{}`)
		if err := validateLayoutToolset(*location.Root.Layout, loaded.Roots, toolsetPath, layoutToolsetFile{
			SchemaVersion: 1,
			Native:        native,
			Extension:     extension,
		}); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func assertAllEarlyToolPointers(t *testing.T, config SessionConfig, wantNonNil bool) {
	t.Helper()
	checks := []struct {
		name string
		set  bool
	}{
		{"NativeReadImage", config.NativeReadImage != nil},
		{"ExtensionLSP", config.ExtensionLSP != nil},
		{"ExtensionWebSearch", config.ExtensionWebSearch != nil},
		{"NativeExec", config.NativeExec != nil},
		{"NativeTask", config.NativeTask != nil},
		{"NativeCodeContext", config.NativeCodeContext != nil},
		{"NativeRecords", config.NativeRecords != nil},
		{"NativeRequestDraft", config.NativeRequestDraft != nil},
		{"NativeSkill", config.NativeSkill != nil},
		{"ExtensionDecideSystemone", config.ExtensionDecideSystemone != nil},
		{"NativeSubagent", config.NativeSubagent != nil},
		{"NativeProfileMessage", config.NativeProfileMessage != nil},
		{"NativeToolSmith", config.NativeToolSmith != nil},
		{"ExtensionTranscript", config.ExtensionTranscript != nil},
		{"ExtensionTranscripts", config.ExtensionTranscripts != nil},
		{"NativeLoadTool", config.NativeLoadTool != nil},
		{"NativeTurnSummary", config.NativeTurnSummary != nil},
	}
	for _, check := range checks {
		if check.set != wantNonNil {
			t.Errorf("%s non-nil = %v, want %v", check.name, check.set, wantNonNil)
		}
	}
}

func TestToolSettingsTypedLandingLayoutSession(t *testing.T) {
	t.Run("all 16 early sections enabled populate all 16 typed pointers", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		native["async"] = json.RawMessage(`{}`)
		raw := marshalToolsetSections(t, native, extension)
		location, _ := layoutLocation(t, layouttest.Spec{ToolsetRaw: raw})
		config, err := LoadSessionSettings(location, "", "")
		if err != nil {
			t.Fatalf("LoadSessionSettings: %v", err)
		}
		assertAllEarlyToolPointers(t, config, true)
		if config.NativeAsync == nil {
			t.Error("NativeAsync == nil, want non-nil")
		}
	})

	t.Run("all 16 early sections absent leave all 16 typed pointers nil", func(t *testing.T) {
		location, _ := layoutLocation(t, layouttest.Spec{})
		config, err := LoadSessionSettings(location, "", "")
		if err != nil {
			t.Fatalf("LoadSessionSettings: %v", err)
		}
		assertAllEarlyToolPointers(t, config, false)
		if config.NativeAsync != nil {
			t.Errorf("NativeAsync = %+v, want nil", config.NativeAsync)
		}
	})
}

func TestToolSettingsTypedLandingAgentToolsets(t *testing.T) {
	t.Run("loadAgentToolsets populates allowed typed pointers and clears nil when absent", func(t *testing.T) {
		native, extension := minimalValidEarlySections()
		delete(native, "profile_message")
		native["async"] = json.RawMessage(`{}`)
		allRaw := marshalToolsetSections(t, native, extension)

		config, err := loadToolsetSession(t, layouttest.Spec{
			Native: map[string]any{
				"async": map[string]any{},
				"subagent": map[string]any{
					"agents": map[string]any{
						"full":  map[string]any{"toolset": "extra/all"},
						"empty": map[string]any{"toolset": "extra/empty"},
					},
				},
			},
		}, map[string]string{
			"extra/all":   allRaw,
			"extra/empty": `{"native":{}}`,
		})
		if err != nil {
			t.Fatalf("loadToolsetSession: %v", err)
		}

		derivedAll, ok := config.AgentToolsets["extra/all"]
		if !ok {
			t.Fatalf("missing AgentToolsets[extra/all]: %v", config.AgentToolsets)
		}
		for _, check := range []struct {
			name string
			set  bool
			want bool
		}{
			{"NativeReadImage", derivedAll.NativeReadImage != nil, true},
			{"ExtensionLSP", derivedAll.ExtensionLSP != nil, true},
			{"ExtensionWebSearch", derivedAll.ExtensionWebSearch != nil, true},
			{"NativeExec", derivedAll.NativeExec != nil, true},
			{"NativeTask", derivedAll.NativeTask != nil, true},
			{"NativeCodeContext", derivedAll.NativeCodeContext != nil, true},
			{"NativeRecords", derivedAll.NativeRecords != nil, true},
			{"NativeRequestDraft", derivedAll.NativeRequestDraft != nil, true},
			{"NativeSkill", derivedAll.NativeSkill != nil, true},
			{"ExtensionDecideSystemone", derivedAll.ExtensionDecideSystemone != nil, true},
			{"NativeSubagent", derivedAll.NativeSubagent != nil, false},
			{"NativeProfileMessage", derivedAll.NativeProfileMessage != nil, false},
			{"NativeToolSmith", derivedAll.NativeToolSmith != nil, true},
			{"ExtensionTranscript", derivedAll.ExtensionTranscript != nil, true},
			{"ExtensionTranscripts", derivedAll.ExtensionTranscripts != nil, true},
			{"NativeLoadTool", derivedAll.NativeLoadTool != nil, true},
			{"NativeTurnSummary", derivedAll.NativeTurnSummary != nil, true},
			{"NativeAsync", derivedAll.NativeAsync != nil, true},
		} {
			if check.set != check.want {
				t.Errorf("extra/all %s non-nil = %v, want %v", check.name, check.set, check.want)
			}
		}

		derivedEmpty, ok := config.AgentToolsets["extra/empty"]
		if !ok {
			t.Fatalf("missing AgentToolsets[extra/empty]: %v", config.AgentToolsets)
		}
		assertAllEarlyToolPointers(t, derivedEmpty, false)
		if derivedEmpty.NativeAsync != nil {
			t.Errorf("extra/empty NativeAsync = %+v, want nil", derivedEmpty.NativeAsync)
		}
	})

	t.Run("loadAgentToolsets runs async needs-check from shared body", func(t *testing.T) {
		fixture := layouttest.Write(t, toolsetSpec(map[string]any{"toolset": "extra/subagent_no_async"}))
		writeToolsetFile(t, fixture, "extra/subagent_no_async", `{"native":{"subagent":{"agents":{}}}}`)
		loaded, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		location, err := Resolve(loaded.Roots, fixture.SessionID)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		_, err = LoadSessionSettings(location, "", "")
		want := "agent finder uses toolset extra/subagent_no_async: " + fixture.SessionFile + ": tools.native.subagent needs tools.native.async to collect, list and stop its handles"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})

	t.Run("loadAgentToolsets observes landed NativeProfileMessage", func(t *testing.T) {
		fixture := layouttest.Write(t, toolsetSpec(map[string]any{"toolset": "extra/profile_message"}))
		writeToolsetFile(t, fixture, "extra/profile_message", `{"native":{"profile_message":{}}}`)
		loaded, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		location, err := Resolve(loaded.Roots, fixture.SessionID)
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		_, err = LoadSessionSettings(location, "", "")
		want := "agent finder uses toolset extra/profile_message: " + fixture.SessionFile + ": tools.native.profile_message is not allowed in a toolset used by an agent (toolset extra/profile_message); a sub-agent cannot message a profile"
		if err == nil || err.Error() != want {
			t.Fatalf("\n got: %v\nwant: %s", err, want)
		}
	})
}

func TestToolSettingsSandboxEndToEndPointerPath(t *testing.T) {
	sandboxSetting := map[string]any{
		"enabled": true,
		"backend": "command",
		"command": []string{"env"},
		"tools":   []string{"exec", "tool_smith", "lsp"},
	}
	lspConfig := map[string]any{
		"servers": map[string]any{
			"go": map[string]any{
				"command":     []string{"gopls"},
				"extensions":  []string{".go"},
				"language_id": "go",
			},
		},
	}

	config, err := loadToolsetSession(t, layouttest.Spec{
		Settings:  map[string]any{"sandbox": sandboxSetting},
		Extension: map[string]any{"lsp": lspConfig},
		Native: map[string]any{
			"exec":       map[string]any{},
			"tool_smith": map[string]any{},
			"async":      map[string]any{},
			"subagent": map[string]any{
				"agents": map[string]any{
					"worker": map[string]any{"toolset": "extra/sandboxed"},
				},
			},
		},
	}, map[string]string{
		"extra/sandboxed": `{"native":{"exec":{},"tool_smith":{},"async":{}},"extension":{"lsp":{"servers":{"go":{"command":["gopls"],"extensions":[".go"],"language_id":"go"}}}}}`,
	})
	if err != nil {
		t.Fatalf("loadToolsetSession: %v", err)
	}
	if config.Sandbox == nil || len(config.Sandbox.ReadOnlyPaths) == 0 {
		t.Fatalf("config.Sandbox = %+v, want non-nil with ReadOnlyPaths", config.Sandbox)
	}
	if config.NativeExec == nil || config.NativeExec.Child.Sandbox != config.Sandbox {
		t.Fatalf("NativeExec.Child.Sandbox = %p, want %p", config.NativeExec.Child.Sandbox, config.Sandbox)
	}
	if config.NativeToolSmith == nil || config.NativeToolSmith.Child.Sandbox != config.Sandbox {
		t.Fatalf("NativeToolSmith.Child.Sandbox = %p, want %p", config.NativeToolSmith.Child.Sandbox, config.Sandbox)
	}
	if config.ExtensionLSP == nil || config.ExtensionLSP.Sandbox != config.Sandbox {
		t.Fatalf("ExtensionLSP.Sandbox = %p, want %p", config.ExtensionLSP.Sandbox, config.Sandbox)
	}

	derived, ok := config.AgentToolsets["extra/sandboxed"]
	if !ok {
		t.Fatalf("missing AgentToolsets[extra/sandboxed]: %v", config.AgentToolsets)
	}
	if derived.Sandbox == nil {
		t.Fatal("derived.Sandbox == nil, want non-nil")
	}
	if derived.NativeExec == nil || derived.NativeExec.Child.Sandbox != derived.Sandbox {
		t.Fatalf("derived NativeExec.Child.Sandbox = %p, want %p", derived.NativeExec.Child.Sandbox, derived.Sandbox)
	}
	if derived.NativeToolSmith == nil || derived.NativeToolSmith.Child.Sandbox != derived.Sandbox {
		t.Fatalf("derived NativeToolSmith.Child.Sandbox = %p, want %p", derived.NativeToolSmith.Child.Sandbox, derived.Sandbox)
	}
	if derived.ExtensionLSP == nil || derived.ExtensionLSP.Sandbox != derived.Sandbox {
		t.Fatalf("derived ExtensionLSP.Sandbox = %p, want %p", derived.ExtensionLSP.Sandbox, derived.Sandbox)
	}
}
