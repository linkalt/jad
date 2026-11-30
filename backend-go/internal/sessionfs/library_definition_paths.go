package sessionfs

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
)

// parseLibraryDefinitionPaths expands only root library entries, never the concrete
// paths composed into session settings. Expansion happens when roots load (and again when
// the resolver reloads them). watch are the folders whose change can change what a glob
// entry matches: the part of each glob before its first pattern character and the folder of
// each match (the live reload checks them; a literal entry is read again on every catalog
// build, so it needs none).
func parseLibraryDefinitionPaths(raw json.RawMessage, where, base string) (paths, watch []string, err error) {
	var values []json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil || values == nil {
		return nil, nil, configError("%s: libraries.tool_definition_paths must be an array of strings", where)
	}
	paths = make([]string, 0, len(values))
	for index, rawValue := range values {
		var value string
		if err := json.Unmarshal(rawValue, &value); err != nil || strings.TrimSpace(value) == "" {
			return nil, nil, configError("%s: libraries.tool_definition_paths[%d] must be a non-empty string", where, index)
		}
		value = strings.TrimSpace(value)
		// Validate the whole input even if Glob would stop at a missing ancestor.
		if _, err := filepath.Match(value, ""); err != nil {
			return nil, nil, configError("%s: libraries.tool_definition_paths[%d] invalid pattern %q: %v", where, index, value, err)
		}
		magic := "*?["
		if runtime.GOOS != "windows" {
			magic += `\`
		}
		if !strings.ContainsAny(value, magic) {
			paths = appendNewStrings(paths, resolveFrom(base, value))
			continue
		}
		pattern := value
		if !filepath.IsAbs(pattern) {
			pattern = filepath.Join(escapeGlobBase(base), pattern)
		}
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return nil, nil, configError("%s: libraries.tool_definition_paths[%d] invalid pattern %q: %v", where, index, value, err)
		}
		if len(matches) == 0 {
			return nil, nil, configError("%s: libraries.tool_definition_paths[%d] pattern %q matched no paths", where, index, value)
		}
		watch = appendNewStrings(watch, globPrefixDir(pattern, magic))
		for _, match := range matches {
			paths = appendNewStrings(paths, filepath.Clean(match))
			watch = appendNewStrings(watch, filepath.Dir(filepath.Clean(match)))
		}
	}
	return paths, watch, nil
}

// globPrefixDir is the deepest folder of pattern that has no pattern character in it.
func globPrefixDir(pattern, magic string) string {
	dir := filepath.Dir(pattern)
	for strings.ContainsAny(dir, magic) {
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return dir
}

// The configured base is a literal directory, not part of the user's pattern.
func escapeGlobBase(base string) string {
	if runtime.GOOS == "windows" {
		return strings.NewReplacer("[", "[[]", "*", "[*]", "?", "[?]").Replace(base)
	}
	return strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`).Replace(base)
}
