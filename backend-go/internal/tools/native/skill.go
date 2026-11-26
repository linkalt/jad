package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"jad/backend-go/internal/contentlibrary"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const skillToolID = "extension.skill"

var skillInputSchema = json.RawMessage(`{
  "type":"object",
  "properties":{
    "name":{"type":"string","description":"Skill name from the list."},
    "filter":{"type":"array","items":{"type":"string"},"description":"Omit name; []=all. On name, description; !>&>OR: items OR, a&b AND, !a NOT; any case; * ? glob else substring; \\ esc."}
  },
  "additionalProperties":false
}`)

const skillDescription = "Load a skill's instructions by name. Call without a name to list available skills."

// skillLibrary is what the skill tool needs from the skill libraries: the global and the
// session's workspace skill folders, read once at start (sessionfs.Libraries), a name in both
// an error. The folders are listed on every call, so a new skill applies without a restart.
type skillLibrary interface {
	List(ctx context.Context) ([]contentlibrary.Asset, error)
	Read(ctx context.Context, name string) (contentlibrary.LoadedSkill, bool, error)
}

type workspaceSkillLibrary struct{ libraries *sessionfs.Libraries }

func (l workspaceSkillLibrary) List(ctx context.Context) ([]contentlibrary.Asset, error) {
	return contentlibrary.ListWorkspaceSkills(ctx, l.libraries)
}

func (l workspaceSkillLibrary) Read(ctx context.Context, name string) (contentlibrary.LoadedSkill, bool, error) {
	return contentlibrary.ReadWorkspaceSkill(ctx, l.libraries, name)
}

// NewSkillTool creates the read-only bridge from the skill libraries of the session's
// workspace to the model.
func NewSkillTool(settings sessionfs.NativeSkillSettings, libraries *sessionfs.Libraries) (tools.Tool, error) {
	if libraries == nil {
		return tools.Tool{}, errors.New("the skill tool needs the libraries of a workspace")
	}
	return newSkillTool(settings, workspaceSkillLibrary{libraries: libraries})
}

func newSkillTool(settings sessionfs.NativeSkillSettings, library skillLibrary) (tools.Tool, error) {
	validator, err := tools.CompileSchema(skillInputSchema)
	if err != nil {
		return tools.Tool{}, fmt.Errorf("compile native skill schema: %w", err)
	}
	return tools.Tool{
		Definition: tools.Definition{
			ID:          skillToolID,
			Source:      "extension",
			Name:        "skill",
			Description: skillDescription,
			InputSchema: append(json.RawMessage(nil), skillInputSchema...),
		},
		Validator:          validator,
		ReadOnly:           true,
		ExampleOperation:   json.RawMessage(`{"name":"agent-tool-design-guidelines"}`),
		NormalizeArguments: normalizeSkillArguments,
		ExecuteResult: func(ctx context.Context, arguments map[string]any, _ tools.ExecutionContext) (tools.Result, error) {
			return executeNativeSkill(ctx, arguments, settings, library)
		},
	}, nil
}

// normalizeSkillArguments matches skill names tolerantly: they are lowercase and
// hyphenated, and a model often writes `Agent_Tool Design` for
// `agent-tool-design`. An empty name means "list", so a blank string is dropped
// instead of failing as an unknown skill.
func normalizeSkillArguments(arguments map[string]any) map[string]any {
	name, ok := arguments["name"].(string)
	if !ok {
		return arguments
	}
	normalized := make(map[string]any, len(arguments))
	for key, value := range arguments {
		normalized[key] = value
	}
	name = hyphenateSkillName(strings.ToLower(trimJSSpace(name)))
	if name == "" {
		delete(normalized, "name")
	} else {
		normalized["name"] = name
	}
	return normalized
}

// hyphenateSkillName replaces each run of whitespace and underscores with one
// hyphen, like JavaScript's replace(/[\s_]+/g, "-").
func hyphenateSkillName(value string) string {
	var builder strings.Builder
	separator := false
	for _, character := range value {
		if character == '_' || isJSSpace(character) {
			if !separator {
				builder.WriteByte('-')
			}
			separator = true
			continue
		}
		separator = false
		builder.WriteRune(character)
	}
	return builder.String()
}

// isJSSpace reports whether the character is JavaScript whitespace, which is
// not the same set as Go's unicode.IsSpace: JavaScript includes U+FEFF and
// excludes U+0085.
func isJSSpace(character rune) bool {
	switch character {
	case '\ufeff':
		return true
	case '\u0085':
		return false
	}
	return unicode.IsSpace(character)
}

func trimJSSpace(value string) string {
	return strings.TrimFunc(value, isJSSpace)
}

// oneLine collapses every whitespace run to a single space, like
// value.replace(/\s+/g, " ").trim().
func oneLine(value string) string {
	return strings.Join(strings.FieldsFunc(value, isJSSpace), " ")
}

// cutUTF8 cuts text to at most maxBytes bytes without leaving half a character.
func cutUTF8(text string, maxBytes int64) (string, bool) {
	if int64(len(text)) <= maxBytes {
		return text, false
	}
	end := int(maxBytes)
	// Step back over continuation bytes so the cut lands on a character boundary.
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end], true
}

func executeNativeSkill(ctx context.Context, arguments map[string]any, settings sessionfs.NativeSkillSettings, library skillLibrary) (tools.Result, error) {
	name, hasName := arguments["name"].(string)
	rawFilter, hasFilter := arguments["filter"]
	if hasName && hasFilter {
		return skillInvalidInput("filter only narrows the list of skills and cannot be combined with name; omit name to list matching skills, or omit filter to load the skill named in name"), nil
	}
	if !hasName {
		var filters filterExpr
		if hasFilter {
			var problem string
			if filters, problem = parseSkillFilters(rawFilter); problem != "" {
				return skillInvalidInput(problem), nil
			}
		}
		skills, err := library.List(ctx)
		if err != nil {
			return tools.Result{}, fmt.Errorf("list skills: %w", err)
		}
		return renderSkillList(filterSkills(skills, filters), settings.MaxBytes), nil
	}

	found, exists, err := library.Read(ctx, name)
	var ambiguous *contentlibrary.AmbiguousError
	if errors.As(err, &ambiguous) {
		// A name in both the global and the workspace library (workspace layout): the model
		// cannot fix it, the person can, so the call says which files.
		res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "skill_ambiguous", ambiguous.Error())
		res.Msg = ambiguous.Error()
		return res, nil
	}
	if err != nil {
		return tools.Result{}, fmt.Errorf("read skill: %w", err)
	}
	if !exists {
		// Recoverable: hand back the valid names so the model can correct itself
		// in one step instead of probing.
		skills, err := library.List(ctx)
		if err != nil {
			return tools.Result{}, fmt.Errorf("list skills: %w", err)
		}
		names := make([]string, 0, len(skills))
		for _, skill := range skills {
			names = append(names, skill.Name)
		}
		available := "none"
		if len(names) > 0 {
			available = strings.Join(names, ", ")
		}
		res := tools.ExecutionErrorResult("", tools.StatusNotFound, "skill_not_found", fmt.Sprintf("Skill %s was not found", name),
			tools.Information{Key: "skill", Value: name}, tools.Information{Key: "available", Value: available})
		if len(names) > 0 {
			res.Fix = map[string]any{"one_of": names}
		}
		return res, nil
	}

	text, cut := cutUTF8(found.Asset.Content, settings.MaxBytes)
	var head []tools.Information
	if cut {
		head = []tools.Information{{Key: "cut", Value: true}}
	}
	return tools.Result{
		Head: head,
		Body: text,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}, nil
}

func skillInvalidInput(message string) tools.Result {
	res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "invalid_input", message)
	res.Msg = message
	return res
}

// parseSkillFilters prepares the list filter once: every item must be a non-blank string,
// trimmed and lower-cased. A blank item is refused rather than widening the list to all skills.
// The second result is an agent-facing correction when the filter is unusable.
func parseSkillFilters(raw any) (filterExpr, string) {
	var items []string
	switch typed := raw.(type) {
	case []string:
		items = typed
	case []any:
		items = make([]string, 0, len(typed))
		for _, item := range typed {
			text, ok := item.(string)
			if !ok {
				return filterExpr{}, "filter must be an array of strings; pass each pattern as one string, or omit filter to list every skill"
			}
			items = append(items, text)
		}
	default:
		return filterExpr{}, "filter must be an array of strings; pass each pattern as one string, or omit filter to list every skill"
	}
	texts := make([]string, 0, len(items))
	for _, item := range items {
		text := strings.TrimSpace(item)
		if text == "" {
			return filterExpr{}, "filter patterns must not be blank; remove the empty pattern, or pass [] or omit filter to list every skill"
		}
		texts = append(texts, text)
	}
	filters, err := compileFilterExpr(texts)
	if err != nil {
		return filterExpr{}, "filter is invalid: " + err.Error() + "; fix the pattern, or omit filter to list every skill"
	}
	return filters, ""
}

// filterSkills keeps, in order, the skills where every filter matches the listed name or the
// listed one-line description. Without filters the input is returned unchanged.
func filterSkills(skills []contentlibrary.Asset, filters filterExpr) []contentlibrary.Asset {
	if filters.Empty() {
		return skills
	}
	matched := make([]contentlibrary.Asset, 0, len(skills))
	for _, skill := range skills {
		if filters.MatchesFields(skill.Name, oneLine(skill.Description)) {
			matched = append(matched, skill)
		}
	}
	return matched
}

func renderSkillList(skills []contentlibrary.Asset, maxBytes int64) tools.Result {
	if len(skills) == 0 {
		return tools.Result{
			Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
		}
	}
	lines := make([]string, 0, len(skills))
	for _, skill := range skills {
		lines = append(lines, skill.Name+": "+oneLine(skill.Description))
	}
	text, cut := cutUTF8(strings.Join(lines, "\n"), maxBytes)
	var head []tools.Information
	if cut {
		head = []tools.Information{{Key: "cut", Value: true}}
	}
	return tools.Result{
		Head: head,
		Body: text,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}
}
