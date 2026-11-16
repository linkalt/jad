package execenv

import (
	"jad/backend-go/internal/tools"
)

// Source is the read-only input passed to every Provider.Build call.
// Providers must not touch the filesystem, process environment, or scratch directory directly.
type Source struct {
	Run           *tools.RunInfo
	Round         *tools.RoundInfo
	WorkRoot      string
	AgentDepth    int
	OwnerPlanMode bool
	// Executable is the absolute, symlink-resolved path of the running jad binary, or empty
	// when it is unknown. The provider never looks it up itself; the launch wiring fills it.
	Executable string
	// Readable reports whether the launched process can read path under its effective sandbox.
	// When nil, readability is unknown and CanRead returns false.
	Readable func(path string) bool
	// Secrets holds resolved secret values (such as model API key values) that must never
	// appear in manifests or snapshots.
	Secrets []string

	redactor *Redactor
}

// CanRead reports whether path is readable by the launched process. Returns false when
// path is empty or Readable is nil.
func (s Source) CanRead(path string) bool {
	if path == "" || s.Readable == nil {
		return false
	}
	return s.Readable(path)
}

// Redactor returns the Source's Redactor, constructing one from Secrets when needed.
func (s Source) Redactor() *Redactor {
	if s.redactor != nil {
		return s.redactor
	}
	return NewRedactor(s.Secrets...)
}

// Redact redacts an arbitrary Go value (struct, map, slice, string, or json.RawMessage)
// according to the P13 rules.
func (s Source) Redact(value any) any {
	redacted, err := s.Redactor().Value(value)
	if err != nil {
		return RedactedPlaceholder
	}
	return redacted
}

// RedactJSON redacts raw JSON bytes according to the P13 rules.
func (s Source) RedactJSON(raw []byte) ([]byte, error) {
	return s.Redactor().JSON(raw)
}

// RedactString redacts credential-bearing URLs and known secret values in text.
func (s Source) RedactString(text string) string {
	return s.Redactor().String(text)
}
