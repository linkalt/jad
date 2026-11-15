// Package execenv builds the informational JAD_* environment variables, manifest, and
// launch-time snapshot files exported to exec child processes.
//
// Providers are registered explicitly in Providers. Build computes environment additions
// and deferred snapshot callbacks without reading the filesystem beyond existence checks
// or invoking snapshot content functions; Result.Write materializes snapshots and the
// context manifest into a scratch directory at launch or standby handover.
package execenv

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const (
	// EnvVersionNumber is the integer version written into context.json.
	EnvVersionNumber = 2
	// EnvVersion is the string value of JAD_ENV_VERSION.
	EnvVersion = "2"

	// EnvVersionName is the core contract version variable.
	EnvVersionName = "JAD_ENV_VERSION"
	// ContextFileName is the variable pointing at the manifest JSON file.
	ContextFileName = "JAD_CONTEXT_FILE"
	// ContextFileBasename is the manifest filename inside the scratch directory.
	ContextFileBasename = "context.json"
)

var (
	validVarNamePattern = regexp.MustCompile(`^JAD_[A-Z0-9_]+$`)

	// coreReservedNames are owned by execenv core and cannot be declared by providers.
	coreReservedNames = map[string]struct{}{
		EnvVersionName:  {},
		ContextFileName: {},
	}

	// execReservedNames are owned by exec itself and cannot be declared by providers.
	execReservedNames = map[string]struct{}{
		"JAD_RESULT":        {},
		"JAD_FUNCTIONS_DIR": {},
		"JAD_RUNNER_DIR":    {},
	}

	// coreManifestKeys are top-level keys in context.json owned by execenv core.
	coreManifestKeys = map[string]struct{}{
		"version":   {},
		"kind":      {},
		"plan_mode": {},
		"errors":    {},
		"variables": {},
	}
)

// VarKind classifies how a variable is built and validated.
type VarKind string

const (
	VarPath     VarKind = "path"
	VarPathList VarKind = "path_list"
	VarValue    VarKind = "value"
	VarSnapshot VarKind = "snapshot"
)

// Valid reports whether k is one of the defined variable kinds.
func (k VarKind) Valid() bool {
	switch k {
	case VarPath, VarPathList, VarValue, VarSnapshot:
		return true
	default:
		return false
	}
}

// VarSpec describes one environment variable a provider may emit.
type VarSpec struct {
	Name        string
	Kind        VarKind
	Description string
	// ManifestKey optionally names the key inside the provider's manifest section where
	// Path, PathList, or Snapshot automatically records its entry. Empty defaults to Name
	// for Path and PathList and omits automatic recording for Snapshot; "-" skips automatic
	// recording when the provider emits its own structured Manifest entry.
	ManifestKey string
}

// ProviderSpec declares a provider's manifest section and the exact set of variables it
// is allowed to emit.
type ProviderSpec struct {
	Section   string
	Variables []VarSpec
}

// Provider builds one informational group of the exec environment.
type Provider interface {
	Spec() ProviderSpec
	Build(src Source, out *Builder) error
}

// Providers is the explicit, ordered registry of execenv providers, in the order of the
// design's variable catalog (§5).
var Providers = []Provider{
	workspaceProvider{},
	sessionProvider{},
	profileProvider{},
	subagentProvider{},
	modelProvider{},
	toolsProvider{},
	promptProvider{},
	runProvider{},
}

// PathEntry is the manifest representation of a filesystem path and whether the launched
// process can read it under its effective sandbox.
type PathEntry struct {
	Path     string `json:"path"`
	Readable bool   `json:"readable"`
}

// VariableInfo describes one registered variable in the manifest's "variables" array.
type VariableInfo struct {
	Name        string  `json:"name"`
	Kind        VarKind `json:"kind"`
	Description string  `json:"description"`
	Set         bool    `json:"set"`
}

// WriteError records a failed snapshot write inside the manifest's "errors" array.
type WriteError struct {
	File  string `json:"file"`
	Error string `json:"error"`
}

// WriteResult reports which variables failed to materialize in the scratch directory and
// therefore must be unset before launch.
type WriteResult struct {
	Unset  []string
	Errors []WriteError
}

// CoreVariables returns the static specifications of variables owned by execenv core.
func CoreVariables() []VarSpec {
	return []VarSpec{
		{
			Name:        EnvVersionName,
			Kind:        VarValue,
			Description: "Exec environment contract version.",
		},
		{
			Name:        ContextFileName,
			Kind:        VarSnapshot,
			Description: "Path to the exec context manifest JSON file.",
		},
	}
}

// ValidateRegistry verifies that every provider in providers has a unique non-reserved
// section, valid unique variable names disjoint from core and exec variables, valid
// kinds, and non-empty descriptions.
func ValidateRegistry(providers []Provider) error {
	seenSections := make(map[string]struct{}, len(providers))
	seenVars := make(map[string]string)

	for i, p := range providers {
		if p == nil {
			return fmt.Errorf("provider at index %d is nil", i)
		}
		spec := p.Spec()
		if spec.Section == "" || strings.TrimSpace(spec.Section) != spec.Section || strings.ContainsAny(spec.Section, " \t\r\n") {
			return fmt.Errorf("provider at index %d has invalid section %q", i, spec.Section)
		}
		if _, reserved := coreManifestKeys[spec.Section]; reserved {
			return fmt.Errorf("provider section %q collides with core manifest key", spec.Section)
		}
		if _, dup := seenSections[spec.Section]; dup {
			return fmt.Errorf("duplicate provider section %q", spec.Section)
		}
		seenSections[spec.Section] = struct{}{}

		for _, v := range spec.Variables {
			if !validVarNamePattern.MatchString(v.Name) {
				return fmt.Errorf("provider %q variable %q does not match ^JAD_[A-Z0-9_]+$", spec.Section, v.Name)
			}
			if _, reserved := coreReservedNames[v.Name]; reserved {
				return fmt.Errorf("provider %q variable %q collides with core variable", spec.Section, v.Name)
			}
			if _, reserved := execReservedNames[v.Name]; reserved {
				return fmt.Errorf("provider %q variable %q collides with exec variable", spec.Section, v.Name)
			}
			if prev, dup := seenVars[v.Name]; dup {
				return fmt.Errorf("variable %q declared by both %q and %q", v.Name, prev, spec.Section)
			}
			seenVars[v.Name] = spec.Section
			if !v.Kind.Valid() {
				return fmt.Errorf("provider %q variable %q has invalid kind %q", spec.Section, v.Name, v.Kind)
			}
			if strings.TrimSpace(v.Description) == "" {
				return fmt.Errorf("provider %q variable %q has empty description", spec.Section, v.Name)
			}
		}
	}
	return nil
}

// ReservedNames returns the sorted list of all variable names owned by core or declared
// in providers' specs. Callers use this list to clear configured overrides before merging
// generated values.
func ReservedNames(providers []Provider) []string {
	seen := make(map[string]struct{}, len(coreReservedNames)+len(providers)*4)
	for name := range coreReservedNames {
		seen[name] = struct{}{}
	}
	for _, p := range providers {
		if p == nil {
			continue
		}
		for _, v := range p.Spec().Variables {
			if v.Name != "" {
				seen[v.Name] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// agentKind returns the contract kind ("profile" or "subagent") for src, shared by the
// core manifest composer and runProvider.
func agentKind(src Source) string {
	if src.AgentDepth > 0 {
		return "subagent"
	}
	return "profile"
}
