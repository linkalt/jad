package native

import (
	"fmt"
	"path/filepath"
	"strings"

	"jad/backend-go/internal/tools"
)

// agentTranscriptFailInfoAllowlist enumerates every non-path Information key passed to
// the transcript tools' fail (DD18/N16). path-valued keys (notably "path") are excluded.
var agentTranscriptFailInfoAllowlist = map[string]bool{
	"available":      true,
	"bytes":          true,
	"scan_max_bytes": true,
	"step":           true,
	"tool":           true,
	"turns":          true,
	"valid":          true,
	"use":            true,
}

func filterAgentFailInfo(allowlist map[string]bool, information ...tools.Information) []tools.Information {
	if len(information) == 0 {
		return nil
	}
	var useValue string
	hasUse := false
	seen := make(map[string]bool, len(information))
	var extra []tools.Information
	for _, item := range information {
		if item.Key == "error_type" || item.Key == "error_code" || !allowlist[item.Key] {
			continue
		}
		if seen[item.Key] {
			continue
		}
		value := flattenAgentInfoValue(item.Value)
		if value == "" || filepath.IsAbs(value) {
			continue
		}
		seen[item.Key] = true
		if item.Key == "use" {
			useValue = value
			hasUse = true
			continue
		}
		extra = append(extra, tools.Information{Key: item.Key, Value: value})
	}
	if !hasUse {
		return extra
	}
	out := make([]tools.Information, 0, 1+len(extra))
	out = append(out, tools.Information{Key: "use", Value: useValue})
	out = append(out, extra...)
	return out
}

func buildTranscriptFailResult(callID string, status tools.Status, code, summary string, allowlist map[string]bool, information ...tools.Information) tools.Result {
	res := tools.ExecutionErrorResult(callID, status, code, summary, information...)
	res.Msg = summary
	res.Head = filterAgentFailInfo(allowlist, information...)
	return res
}

func flattenAgentInfoValue(value any) string {
	if value == nil {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	case []string:
		var clean []string
		for _, entry := range typed {
			if entry != "" && !filepath.IsAbs(entry) {
				clean = append(clean, entry)
			}
		}
		return strings.Join(clean, ", ")
	default:
		return fmt.Sprint(value)
	}
}
