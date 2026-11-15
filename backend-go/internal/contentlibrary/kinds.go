package contentlibrary

// kindDescriptor ties a root-library kind to its folder list.
type kindDescriptor struct {
	kind Kind
	// directories returns the kind's field of the folders as is, without a copy.
	directories func(libraryDirectories) []string
}

// kinds is the closed, ordered set of root-library kinds: prompt, template, skill, command.
var kinds = []kindDescriptor{
	{Prompt, func(d libraryDirectories) []string { return d.prompts }},
	{Template, func(d libraryDirectories) []string { return d.templates }},
	{Skill, func(d libraryDirectories) []string { return d.skills }},
	{Command, func(d libraryDirectories) []string { return d.commands }},
}

// descriptorFor finds the entry of kind; the match is exact and case-sensitive.
func descriptorFor(kind Kind) (kindDescriptor, bool) {
	for _, descriptor := range kinds {
		if descriptor.kind == kind {
			return descriptor, true
		}
	}
	return kindDescriptor{}, false
}

// SupportsKind reports whether kind is one of the root-library kinds.
func SupportsKind(kind Kind) bool {
	_, ok := descriptorFor(kind)
	return ok
}
