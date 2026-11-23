package native

import (
	"encoding/json"
	"fmt"
	"strconv"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/extension"
)

// Defaults for a description parameter whose setting a session struct leaves unset (a zero value,
// as a test builds one). A normalized session always has the real setting, so these only matter
// when a struct was not normalized.
const (
	descriptionLazyLoadMaxDefault       = 16
	descriptionWebSearchMaxDefault      = 10
	descriptionProfileInfoMaxBytes      = 16384
	descriptionHeadlessTimeoutMsDefault = 600000
	descriptionExecTimeoutMsDefault     = 120000
	descriptionExecLangDefault          = "bash"
)

const (
	transcriptAllowPathNote   = "path:<file> allowed."
	transcriptAllowRemoteNote = "remote:<binding>/<session>/<category>/<name> or remote:<binding>/subagent:<session>/<category>/<name>/<run id> reads another JAD server."
)

// descriptionParamsFor returns the values of the {{key}} tokens a tool's definition may use, from
// the session settings in effect. A tool with no parameter gets nil: its definition still goes
// through tools.ApplyDescriptionParams, so a stray token fails the catalog build.
func descriptionParamsFor(config sessionfs.SessionConfig, toolID string) map[string]string {
	switch toolID {
	case loadToolID:
		limit := int64(descriptionLazyLoadMaxDefault)
		if config.NativeLoadTool != nil && config.NativeLoadTool.LoadMax > 0 {
			limit = config.NativeLoadTool.LoadMax
		}
		return map[string]string{"lazy_load_max": formatInt(limit)}
	case extensionTranscriptToolID:
		params := map[string]string{"allow_path_note": "", "allow_remote_note": ""}
		if settings := config.ExtensionTranscript; settings != nil {
			if settings.AllowPath {
				params["allow_path_note"] = transcriptAllowPathNote
			}
			if len(settings.Remotes) > 0 {
				params["allow_remote_note"] = transcriptAllowRemoteNote
			}
		}
		return params
	case extension.WebSearchToolID:
		limit := int64(descriptionWebSearchMaxDefault)
		if config.ExtensionWebSearch != nil && config.ExtensionWebSearch.MaxResults > 0 {
			limit = config.ExtensionWebSearch.MaxResults
		}
		return map[string]string{"max_results": formatInt(limit)}
	case extensionProfileInfoToolID:
		limit := int64(descriptionProfileInfoMaxBytes)
		if config.ExtensionProfileInfo != nil && config.ExtensionProfileInfo.ResponseMaxBytes > 0 {
			limit = config.ExtensionProfileInfo.ResponseMaxBytes
		}
		return map[string]string{"response_max_bytes": formatInt(limit)}
	case requestDraftToolID:
		timeout := int64(descriptionHeadlessTimeoutMsDefault)
		if config.NativeRequestDraft != nil && config.NativeRequestDraft.HeadlessAutoAcceptTimeoutMS > 0 {
			timeout = config.NativeRequestDraft.HeadlessAutoAcceptTimeoutMS
		}
		return map[string]string{"headless_timeout_ms": formatInt(timeout)}
	case execToolID:
		lang, timeout := descriptionExecLangDefault, int64(descriptionExecTimeoutMsDefault)
		if config.NativeExec != nil {
			if config.NativeExec.DefaultLang != "" {
				lang = config.NativeExec.DefaultLang
			}
			if config.NativeExec.Child.TimeoutMs > 0 {
				timeout = config.NativeExec.Child.TimeoutMs
			}
		}
		return map[string]string{"default_lang": lang, "timeout_ms": formatInt(timeout)}
	case turnSummaryToolID:
		defaultTurns, maxTurns := int64(descriptionTurnSummaryDefaultTurns), int64(descriptionTurnSummaryMaxTurns)
		if settings := config.NativeTurnSummary; settings != nil {
			if settings.MaxTurns > 0 {
				maxTurns = settings.MaxTurns
			}
			if settings.DefaultTurns > 0 {
				defaultTurns = settings.DefaultTurns
			} else {
				defaultTurns = min(defaultTurns, maxTurns)
			}
		}
		return map[string]string{"default_turns": formatInt(defaultTurns), "max_turns": formatInt(maxTurns)}
	case subagentToolID, profileMessageToolID, toolSmithToolID:
		wait := asyncmgr.DefaultConfig().MaxWaitMs
		if config.NativeAsync != nil && config.NativeAsync.Config.MaxWaitMs > 0 {
			wait = config.NativeAsync.Config.MaxWaitMs
		}
		return map[string]string{"max_wait_ms": formatInt(wait)}
	}
	return nil
}

func formatInt(value int64) string {
	return strconv.FormatInt(value, 10)
}

// applyToolDescriptionParams is the second phase of a catalog build for one tool: it replaces the
// {{key}} tokens of the definition (already checked against the Go schema by the first phase) with
// the session's values. An unresolved token is a configuration error.
func applyToolDescriptionParams(config sessionfs.SessionConfig, def tools.Definition) (tools.Definition, error) {
	applied, err := tools.ApplyDescriptionParams(def, descriptionParamsFor(config, def.ID))
	if err != nil {
		return tools.Definition{}, &sessionfs.ConfigError{Message: fmt.Sprintf("%s: %v", config.SettingPath, err)}
	}
	return applied, nil
}

// applyToolSchemaParams is applyToolDescriptionParams for the input schema a constructor built
// for tool id, which a tool keeps apart from its definition's description (that one also holds a
// list of profiles or agents that are not a template and are never scanned for tokens).
func applyToolSchemaParams(config sessionfs.SessionConfig, id string, schema json.RawMessage) (json.RawMessage, error) {
	applied, err := applyToolDescriptionParams(config, tools.Definition{ID: id, InputSchema: schema})
	if err != nil {
		return nil, err
	}
	return applied.InputSchema, nil
}
