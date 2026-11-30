package native

import (
	"os"
	"path/filepath"
	"strings"
)

// Reading core.hooksPath for the sandbox's fixed rules (sandboxHooksPathRules) in plain Go:
// jad runs no git for it, so nothing the repository's configuration names can run. Only what
// the rules need is understood: sections and keys, quoted and escaped values, comments, and
// the include and includeIf paths of a configuration file (includeIf conditions are not
// evaluated: every path is read, which only protects more).

const (
	// gitConfigIncludeDepth is how deep includes are followed; git itself stops at 10.
	gitConfigIncludeDepth = 5
	// gitConfigFiles bounds the files one read opens, includes counted.
	gitConfigFiles = 32
	// gitConfigFileBytes bounds one file read; a larger one is not read.
	gitConfigFileBytes = 1 << 20
)

// gitConfigHooksPaths are the non-empty core.hooksPath values of the files, in order, as
// written but for a leading "~/" filled in from home. Includes are read where they stand,
// relative to the including file's folder; a file that cannot be read is skipped.
func gitConfigHooksPaths(files []string, home string) []string {
	reader := &gitConfigReader{home: home, seen: map[string]bool{}}
	for _, file := range files {
		reader.read(file, 0)
	}
	return reader.values
}

type gitConfigReader struct {
	home   string
	seen   map[string]bool
	opened int
	values []string
}

func (r *gitConfigReader) read(file string, depth int) {
	file = filepath.Clean(file)
	if depth > gitConfigIncludeDepth || r.opened >= gitConfigFiles || r.seen[file] {
		return
	}
	info, err := os.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > gitConfigFileBytes {
		return
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return
	}
	r.opened++
	r.seen[file] = true
	// A file may be read again by a later, separate include chain: only a cycle (a file that
	// includes itself, however far down) is refused.
	defer delete(r.seen, file)
	section := ""
	for _, line := range gitConfigLines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			name, rest, ok := gitConfigSection(line)
			if !ok {
				section = ""
				continue
			}
			section = name
			line = strings.TrimSpace(rest)
			if line == "" || line[0] == '#' || line[0] == ';' {
				continue
			}
		}
		key, value, ok := gitConfigKey(line)
		if !ok {
			continue
		}
		switch {
		case section == "core" && key == "hookspath":
			if value = strings.TrimSpace(value); value != "" {
				r.values = append(r.values, gitConfigPath(value, r.home, ""))
			}
		case (section == "include" || section == "includeif") && key == "path":
			if value = strings.TrimSpace(value); value != "" {
				r.read(gitConfigPath(value, r.home, filepath.Dir(file)), depth+1)
			}
		}
	}
}

// gitConfigPath is a path value with "~/" filled in and, when base is not empty, a relative
// path made relative to it.
func gitConfigPath(value, home, base string) string {
	switch {
	case value == "~" && home != "":
		return home
	case strings.HasPrefix(value, "~/") && home != "":
		return filepath.Join(home, value[2:])
	case base != "" && !filepath.IsAbs(value):
		return filepath.Join(base, value)
	}
	return value
}

// gitConfigLines are the logical lines of a configuration file: a line that ends in a
// backslash goes on in the next one.
func gitConfigLines(text string) []string {
	var lines []string
	var pending strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimRight(line, " \t")
		if strings.HasSuffix(trimmed, "\\") && (len(trimmed)-len(strings.TrimRight(trimmed, "\\")))%2 == 1 {
			pending.WriteString(trimmed[:len(trimmed)-1])
			continue
		}
		pending.WriteString(line)
		lines = append(lines, pending.String())
		pending.Reset()
	}
	if pending.Len() > 0 {
		lines = append(lines, pending.String())
	}
	return lines
}

// gitConfigSection reads a section header at the start of line: the section name in lower
// case, and "" for the name of a section with a subsection (only [core] and [include]
// without one count), and what follows the closing bracket.
func gitConfigSection(line string) (name, rest string, ok bool) {
	body := line[1:]
	end := strings.IndexAny(body, " \t]\"")
	if end < 0 {
		return "", "", false
	}
	name = strings.ToLower(body[:end])
	body = body[end:]
	if strings.Contains(name, ".") {
		// The old [section.subsection] form.
		name = ""
	}
	if body[0] == ']' {
		return name, body[1:], true
	}
	body = strings.TrimLeft(body, " \t")
	if body == "" || body[0] != '"' {
		return "", "", false
	}
	// A subsection: quoted, with backslash escapes.
	closed := false
	index := 1
	for ; index < len(body); index++ {
		if body[index] == '\\' {
			index++
			continue
		}
		if body[index] == '"' {
			closed = true
			break
		}
	}
	if !closed {
		return "", "", false
	}
	body = strings.TrimLeft(body[index+1:], " \t")
	if body == "" || body[0] != ']' {
		return "", "", false
	}
	if name != "includeif" {
		// A section with a subsection is none of core, include or includeIf's plain forms.
		name = ""
	}
	return name, body[1:], true
}

// gitConfigKey reads "name = value" or a bare "name" (a boolean: empty value). The key is in
// lower case; the value has its quotes and escapes resolved and its comment cut off.
func gitConfigKey(line string) (key, value string, ok bool) {
	end := 0
	for end < len(line) && (line[end] == '-' || line[end] >= '0' && line[end] <= '9' || line[end] >= 'a' && line[end] <= 'z' || line[end] >= 'A' && line[end] <= 'Z') {
		end++
	}
	if end == 0 {
		return "", "", false
	}
	key = strings.ToLower(line[:end])
	rest := strings.TrimLeft(line[end:], " \t")
	if rest == "" || rest[0] == '#' || rest[0] == ';' {
		return key, "", true
	}
	if rest[0] != '=' {
		return "", "", false
	}
	return key, gitConfigValue(strings.TrimLeft(rest[1:], " \t")), true
}

// gitConfigValue resolves a value: double quotes group (and keep white space and comment
// characters), backslash escapes \n \t \b \\ \" and a comment starts at an unquoted # or ;.
// White space after the last unquoted character is dropped.
func gitConfigValue(raw string) string {
	var value strings.Builder
	quoted := false
	trailing := 0 // bytes of unquoted white space at the end of value
	for index := 0; index < len(raw); index++ {
		char := raw[index]
		switch {
		case char == '\\' && index+1 < len(raw):
			index++
			switch raw[index] {
			case 'n':
				value.WriteByte('\n')
			case 't':
				value.WriteByte('\t')
			case 'b':
				value.WriteByte('\b')
			default:
				value.WriteByte(raw[index])
			}
			trailing = 0
		case char == '"':
			quoted = !quoted
			trailing = 0
		case !quoted && (char == '#' || char == ';'):
			return value.String()[:value.Len()-trailing]
		case !quoted && (char == ' ' || char == '\t'):
			value.WriteByte(char)
			trailing++
		default:
			value.WriteByte(char)
			trailing = 0
		}
	}
	return value.String()[:value.Len()-trailing]
}

// sandboxHooksPathRules keep each core.hooksPath the repository configures read-only where a
// writable path covers it (existing or not), so a call cannot plant the hooks the person's own
// git runs next. The path is read from the repository's configuration files (gitConfigFilesOf)
// and, when relative, taken from the checkout's top folder as git does. A path that is, or
// holds, a writable root is left out (it could only be kept by making the whole root
// read-only), as is one an earlier rule already keeps read-only or hidden, a path that cannot
// be a folder to make, and one that is a link to nowhere.
func sandboxHooksPathRules(place sandboxPlace, common, ownGitDir string, writable []string, earlier []sandboxRule) []sandboxRule {
	home, _ := os.UserHomeDir()
	values := gitConfigHooksPaths(gitConfigFilesOf(common, ownGitDir), home)
	if len(values) == 0 {
		return nil
	}
	top := checkoutTop(place.workspace)
	var rules []sandboxRule
	var done []string
	for _, value := range values {
		if !filepath.IsAbs(value) {
			value = filepath.Join(top, value)
		}
		real, ok := resolveBelowExisting(filepath.Clean(value))
		if !ok || containsString(done, real) || !insideAny(real, writable) || holdsAnyRoot(real, writable) || keptByRules(real, earlier) {
			continue
		}
		rule := sandboxRule{kind: sandboxReadOnly, path: real, dir: true}
		if info, err := os.Stat(real); err == nil {
			rule.dir = info.IsDir()
		} else if _, lstatErr := os.Lstat(real); lstatErr == nil {
			continue
		} else {
			rule.missing = true
		}
		done = append(done, real)
		rules = append(rules, rule)
	}
	return rules
}

// checkoutTop is the top folder of the checkout that holds workspace (the first folder from
// workspace up that has a .git), workspace itself when there is none.
func checkoutTop(workspace string) string {
	if real, err := filepath.EvalSymlinks(workspace); err == nil {
		workspace = real
	}
	for current := filepath.Clean(workspace); ; current = filepath.Dir(current) {
		if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
			return current
		}
		if parent := filepath.Dir(current); parent == current {
			return filepath.Clean(workspace)
		}
	}
}

// resolveBelowExisting is path with every link resolved in the part that exists; the part that
// does not exist is kept as written. False when the part that exists is not a folder.
func resolveBelowExisting(path string) (string, bool) {
	rest := ""
	for current := path; ; {
		real, err := filepath.EvalSymlinks(current)
		if err == nil {
			if rest != "" {
				if info, statErr := os.Stat(real); statErr != nil || !info.IsDir() {
					return "", false
				}
			}
			return filepath.Join(real, rest), true
		}
		parent := filepath.Dir(current)
		if parent == current {
			return "", false
		}
		rest = filepath.Join(filepath.Base(current), rest)
		current = parent
	}
}

// holdsAnyRoot reports whether path is one of the roots or holds one.
func holdsAnyRoot(path string, roots []string) bool {
	for _, root := range roots {
		if pathInside(root, path) {
			return true
		}
	}
	return false
}

// keptByRules reports whether an earlier rule already leaves path unwritable: it lies inside a
// read-only or hidden folder, and not inside what the rule binds writable again.
func keptByRules(path string, rules []sandboxRule) bool {
	for _, rule := range rules {
		if (rule.kind != sandboxReadOnly && rule.kind != sandboxHide) || !pathInside(path, rule.path) {
			continue
		}
		writes := insideAny(path, rule.inner)
		for _, keep := range rule.keep {
			if pathInside(path, keep.path) && (keep.write || insideAny(path, keep.inner)) {
				writes = true
			}
		}
		if !writes {
			return true
		}
	}
	return false
}
