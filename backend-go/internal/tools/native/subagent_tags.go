package native

// normalizeSubagentTags preserves presence, including an explicitly empty array, and
// keeps invalid members for validation rather than silently turning them into tags.
func normalizeSubagentTags(arguments map[string]any) {
	if tags, present := arguments["tags"]; present {
		arguments["tags"] = normalizeTaskArray(tags, true)
	}
}

// normalizeAndValidateTags is also used at runtime: internal callers of Execute may
// bypass the catalog normalizer and schema validator. Only tags are normalized here.
func (s *subagentTool) normalizeAndValidateTags(arguments map[string]any) bool {
	normalizeSubagentTags(arguments)
	tags, present := arguments["tags"]
	if !present {
		return true
	}
	_, valid := taskStringArray(tags, s.settings.MaxTags, s.settings.MaxTagChars)
	return valid
}

// effectiveTags resolves presence before admission. Persisted tags are already canonical
// strings, not decoded argument arrays; validate inherited metadata against today's limits.
func (s *subagentTool) effectiveTags(arguments map[string]any, inherited []string) ([]string, bool) {
	if value, present := arguments["tags"]; present {
		return taskStringArray(value, s.settings.MaxTags, s.settings.MaxTagChars)
	}
	if int64(len(inherited)) > s.settings.MaxTags {
		return nil, false
	}
	for _, tag := range inherited {
		if !validTaskText(tag, s.settings.MaxTagChars) {
			return nil, false
		}
	}
	return append([]string(nil), inherited...), true
}
