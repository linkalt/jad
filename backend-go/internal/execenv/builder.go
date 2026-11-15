package execenv

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Options customizes BuildWithOptions, primarily for deterministic testing.
type Options struct {
	// Providers overrides the default Providers registry when non-nil.
	Providers []Provider
	// Stat overrides os.Stat for path existence checks when non-nil.
	Stat func(string) (os.FileInfo, error)
	// WriteFile overrides atomic file writing in Result.Write when non-nil.
	WriteFile func(path string, data []byte) error
	// Logger receives warnings for provider errors, off-spec emissions, and write errors.
	// Defaults to slog.Default() when nil.
	Logger *slog.Logger
}

// Builder collects one provider's emitted environment variables, snapshots, and manifest
// entries while enforcing the provider's static Spec.
type Builder struct {
	spec      ProviderSpec
	specVars  map[string]VarSpec
	src       Source
	stat      func(string) (os.FileInfo, error)
	logger    *slog.Logger
	env       map[string]string
	snapshots []snapshotEntry
	snapIndex map[string]int
	snapFiles map[string]string
	manifest  map[string]any
}

type snapshotEntry struct {
	section     string
	varName     string
	file        string
	manifestKey string
	content     func() ([]byte, error)
}

type sectionResult struct {
	name string
	data map[string]any
}

// Result is the immutable output of Build: environment additions, reserved variable names,
// and a Write method to materialize snapshots and context.json into a scratch directory.
type Result struct {
	staticEnv map[string]string
	reserved  []string
	allVars   []VarSpec
	agentKind string
	planMode  bool
	sections  []sectionResult
	snapshots []snapshotEntry
	redactor  *Redactor
	writeFile func(path string, data []byte) error
	logger    *slog.Logger
}

// Build runs all registered Providers using default filesystem and logging hooks.
func Build(src Source) Result {
	return BuildWithOptions(src, Options{})
}

// BuildWithOptions runs providers with the supplied Options and returns an immutable Result.
// Provider failures and panics are isolated per provider.
func BuildWithOptions(src Source, opts Options) Result {
	providers := Providers
	if opts.Providers != nil {
		providers = opts.Providers
	}
	stat := os.Stat
	if opts.Stat != nil {
		stat = opts.Stat
	}
	writeFile := writeAtomicFile
	if opts.WriteFile != nil {
		writeFile = opts.WriteFile
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	src.redactor = NewRedactor(src.Secrets...)

	staticEnv := map[string]string{
		EnvVersionName: EnvVersion,
	}
	coreVars := CoreVariables()
	allVars := make([]VarSpec, 0, len(coreVars)+len(providers)*4)
	allVars = append(allVars, coreVars...)

	sections := make([]sectionResult, 0, len(providers))
	var snapshots []snapshotEntry
	usedFiles := map[string]struct{}{
		ContextFileBasename: {},
	}

	for _, p := range providers {
		if p == nil {
			logger.Warn("execenv skipped nil provider")
			continue
		}
		spec, pb, err := runProviderSafe(p, src, stat, logger)
		allVars = append(allVars, spec.Variables...)

		if err != nil {
			logger.Warn("execenv provider failed", "section", spec.Section, "error", err)
			if spec.Section != "" {
				sections = append(sections, sectionResult{
					name: spec.Section,
					data: map[string]any{"error": err.Error()},
				})
			}
			continue
		}

		for k, v := range pb.env {
			staticEnv[k] = v
		}
		for _, snap := range pb.snapshots {
			if _, exists := usedFiles[snap.file]; exists {
				logger.Warn("execenv duplicate snapshot file", "section", spec.Section, "file", snap.file, "variable", snap.varName)
				continue
			}
			usedFiles[snap.file] = struct{}{}
			snapshots = append(snapshots, snap)
		}
		sections = append(sections, sectionResult{
			name: spec.Section,
			data: pb.manifest,
		})
	}

	return Result{
		staticEnv: staticEnv,
		reserved:  ReservedNames(providers),
		allVars:   allVars,
		agentKind: agentKind(src),
		planMode:  src.OwnerPlanMode,
		sections:  sections,
		snapshots: snapshots,
		redactor:  src.redactor,
		writeFile: writeFile,
		logger:    logger,
	}
}

func runProviderSafe(p Provider, src Source, stat func(string) (os.FileInfo, error), logger *slog.Logger) (spec ProviderSpec, pb *Builder, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	spec = p.Spec()
	pb = newBuilder(spec, src, stat, logger)
	err = p.Build(src, pb)
	return spec, pb, err
}

func newBuilder(spec ProviderSpec, src Source, stat func(string) (os.FileInfo, error), logger *slog.Logger) *Builder {
	specVars := make(map[string]VarSpec, len(spec.Variables))
	for _, v := range spec.Variables {
		specVars[v.Name] = v
	}
	return &Builder{
		spec:      spec,
		specVars:  specVars,
		src:       src,
		stat:      stat,
		logger:    logger,
		env:       make(map[string]string),
		snapIndex: make(map[string]int),
		snapFiles: make(map[string]string),
		manifest:  make(map[string]any),
	}
}

func (b *Builder) lookupSpec(name string, kind VarKind) (VarSpec, bool) {
	v, ok := b.specVars[name]
	if !ok {
		b.logger.Warn("execenv provider emitted off-spec variable", "section", b.spec.Section, "variable", name, "kind", string(kind))
		return VarSpec{}, false
	}
	if v.Kind != kind {
		b.logger.Warn("execenv provider emitted variable with mismatched kind", "section", b.spec.Section, "variable", name, "got", string(kind), "want", string(v.Kind))
		return VarSpec{}, false
	}
	return v, true
}

// InspectPath checks whether path is non-empty, absolute, and exists on disk, and
// evaluates its readability via Source.CanRead.
func (b *Builder) InspectPath(path string) (PathEntry, bool) {
	if path == "" || !filepath.IsAbs(path) {
		return PathEntry{}, false
	}
	if _, err := b.stat(path); err != nil {
		return PathEntry{}, false
	}
	return PathEntry{
		Path:     path,
		Readable: b.src.CanRead(path),
	}, true
}

// Path validates path (absolute and existing) and checks readability; sets name in the
// environment only when readable, and records {"path", "readable"} in the manifest either way.
func (b *Builder) Path(name, path string) (PathEntry, bool) {
	v, ok := b.lookupSpec(name, VarPath)
	if !ok {
		return PathEntry{}, false
	}
	entry, exists := b.InspectPath(path)
	if !exists {
		delete(b.env, name)
		if v.ManifestKey != "-" {
			key := v.ManifestKey
			if key == "" {
				key = name
			}
			delete(b.manifest, key)
		}
		return PathEntry{}, false
	}
	if entry.Readable {
		b.env[name] = entry.Path
	} else {
		delete(b.env, name)
	}
	if v.ManifestKey != "-" {
		key := v.ManifestKey
		if key == "" {
			key = name
		}
		b.manifest[key] = entry
	}
	return entry, true
}

// PathList applies Path rules to each item in paths in order, sets name to the OS-joined
// readable paths (omitting name when none are readable), and records the existing items
// in the manifest.
func (b *Builder) PathList(name string, paths []string) []PathEntry {
	v, ok := b.lookupSpec(name, VarPathList)
	if !ok {
		return nil
	}
	if len(paths) == 0 {
		delete(b.env, name)
		if v.ManifestKey != "-" {
			key := v.ManifestKey
			if key == "" {
				key = name
			}
			delete(b.manifest, key)
		}
		return nil
	}
	entries := make([]PathEntry, 0, len(paths))
	readable := make([]string, 0, len(paths))
	for _, p := range paths {
		entry, exists := b.InspectPath(p)
		if !exists {
			continue
		}
		entries = append(entries, entry)
		if entry.Readable {
			readable = append(readable, entry.Path)
		}
	}
	if len(readable) > 0 {
		b.env[name] = strings.Join(readable, string(os.PathListSeparator))
	} else {
		delete(b.env, name)
	}
	if v.ManifestKey != "-" && len(entries) > 0 {
		key := v.ManifestKey
		if key == "" {
			key = name
		}
		b.manifest[key] = entries
	}
	return entries
}

// Value sets a plain value variable; an empty string leaves the variable unset.
func (b *Builder) Value(name, text string) {
	if _, ok := b.lookupSpec(name, VarValue); !ok {
		return
	}
	if text == "" {
		delete(b.env, name)
		return
	}
	b.env[name] = text
}

// Snapshot declares a snapshot file at a fixed basename inside the scratch directory.
// content is deferred until Result.Write is called at launch or standby handover.
func (b *Builder) Snapshot(name, file string, content func() ([]byte, error)) {
	v, ok := b.lookupSpec(name, VarSnapshot)
	if !ok {
		return
	}
	if !validSnapshotFilename(file) || content == nil {
		b.logger.Warn("execenv provider declared invalid snapshot", "section", b.spec.Section, "variable", name, "file", file)
		return
	}
	if prevVar, dup := b.snapFiles[file]; dup && prevVar != name {
		b.logger.Warn("execenv provider reused snapshot filename", "section", b.spec.Section, "variable", name, "file", file, "existing", prevVar)
		return
	}
	entry := snapshotEntry{
		section:     b.spec.Section,
		varName:     name,
		file:        file,
		manifestKey: v.ManifestKey,
		content:     content,
	}
	if idx, exists := b.snapIndex[name]; exists {
		oldFile := b.snapshots[idx].file
		delete(b.snapFiles, oldFile)
		b.snapshots[idx] = entry
		b.snapFiles[file] = name
		return
	}
	b.snapIndex[name] = len(b.snapshots)
	b.snapshots = append(b.snapshots, entry)
	b.snapFiles[file] = name
}

// Manifest adds structured data to this provider's manifest section. Passing nil removes key.
func (b *Builder) Manifest(key string, value any) {
	if key == "" {
		b.logger.Warn("execenv provider emitted empty manifest key", "section", b.spec.Section)
		return
	}
	if value == nil {
		delete(b.manifest, key)
		return
	}
	b.manifest[key] = value
}

func validSnapshotFilename(file string) bool {
	if file == "" || file == "." || file == ".." || file == ContextFileBasename {
		return false
	}
	if filepath.Base(file) != file {
		return false
	}
	return !strings.ContainsAny(file, `/\`)
}

// Env returns a fresh copy of the environment variables for scratchDir, including
// JAD_ENV_VERSION, JAD_CONTEXT_FILE, and all declared snapshot paths. Passing a
// placeholder directory (such as a standby pool key directory) yields deterministic
// entries without invoking snapshot content callbacks or touching disk.
func (r Result) Env(scratchDir string) map[string]string {
	out := make(map[string]string, len(r.staticEnv)+len(r.snapshots)+1)
	maps.Copy(out, r.staticEnv)
	if scratchDir != "" {
		out[ContextFileName] = filepath.Join(scratchDir, ContextFileBasename)
		for _, snap := range r.snapshots {
			out[snap.varName] = filepath.Join(scratchDir, snap.file)
		}
	}
	return out
}

// Reserved returns a fresh sorted slice of all variable names owned by core or declared
// in the registered providers' specs.
func (r Result) Reserved() []string {
	return slices.Clone(r.reserved)
}

// Write materializes every declared snapshot file and context.json into scratchDir using
// atomic temp-and-rename writes. Snapshot failures unset only the failing snapshot's
// variable and record an entry under "errors"; a manifest failure unsets only
// JAD_CONTEXT_FILE. Write never mutates Result and is safe to retry in a new directory.
func (r Result) Write(scratchDir string) WriteResult {
	if scratchDir == "" {
		unset := make([]string, 0, len(r.snapshots)+1)
		for _, snap := range r.snapshots {
			unset = append(unset, snap.varName)
		}
		unset = append(unset, ContextFileName)
		r.logger.Warn("execenv write skipped: scratch directory is empty")
		return WriteResult{
			Unset: unset,
			Errors: []WriteError{{
				File:  ContextFileBasename,
				Error: "scratch directory is empty",
			}},
		}
	}

	writtenSnapshots := make(map[string]string, len(r.snapshots))
	sectionSnapPaths := make(map[string]map[string]string)
	var unset []string
	var writeErrs []WriteError

	for _, snap := range r.snapshots {
		data, err := runSnapshotSafe(snap.content)
		if err == nil {
			data = r.scrubSnapshotBytes(snap.file, data)
			target := filepath.Join(scratchDir, snap.file)
			err = r.writeFile(target, data)
			if err == nil {
				writtenSnapshots[snap.varName] = target
				if snap.manifestKey != "" && snap.manifestKey != "-" {
					if sectionSnapPaths[snap.section] == nil {
						sectionSnapPaths[snap.section] = make(map[string]string)
					}
					sectionSnapPaths[snap.section][snap.manifestKey] = target
				}
				continue
			}
		}
		r.logger.Warn("execenv snapshot write failed", "file", snap.file, "variable", snap.varName, "error", err)
		unset = append(unset, snap.varName)
		writeErrs = append(writeErrs, WriteError{
			File:  snap.file,
			Error: err.Error(),
		})
	}

	manifest := make(map[string]any, len(r.sections)+5)
	manifest["version"] = EnvVersionNumber
	manifest["kind"] = r.agentKind
	manifest["plan_mode"] = r.planMode
	for _, sec := range r.sections {
		if sec.name == "" {
			continue
		}
		secCopy := maps.Clone(sec.data)
		if extra := sectionSnapPaths[sec.name]; len(extra) > 0 {
			if secCopy == nil {
				secCopy = make(map[string]any, len(extra))
			}
			for k, v := range extra {
				secCopy[k] = v
			}
		}
		if len(secCopy) > 0 {
			manifest[sec.name] = secCopy
		}
	}

	varsInfo := make([]VariableInfo, 0, len(r.allVars))
	for _, v := range r.allVars {
		var isSet bool
		switch v.Name {
		case EnvVersionName, ContextFileName:
			isSet = true
		default:
			if v.Kind == VarSnapshot {
				_, isSet = writtenSnapshots[v.Name]
			} else {
				_, isSet = r.staticEnv[v.Name]
			}
		}
		varsInfo = append(varsInfo, VariableInfo{
			Name:        v.Name,
			Kind:        v.Kind,
			Description: v.Description,
			Set:         isSet,
		})
	}
	manifest["variables"] = varsInfo
	if len(writeErrs) > 0 {
		manifest["errors"] = writeErrs
	}

	rawManifest, err := json.Marshal(manifest)
	if err == nil {
		rawManifest, err = r.redactor.JSON(rawManifest)
	}
	if err == nil {
		err = r.writeFile(filepath.Join(scratchDir, ContextFileBasename), rawManifest)
	}
	if err != nil {
		r.logger.Warn("execenv manifest write failed", "file", ContextFileBasename, "error", err)
		unset = append(unset, ContextFileName)
		writeErrs = append(writeErrs, WriteError{
			File:  ContextFileBasename,
			Error: err.Error(),
		})
	}

	return WriteResult{
		Unset:  unset,
		Errors: writeErrs,
	}
}

func (r Result) scrubSnapshotBytes(file string, data []byte) []byte {
	if strings.HasSuffix(strings.ToLower(file), ".json") {
		if scrubbed, err := r.redactor.ScrubJSONSecrets(data); err == nil {
			return scrubbed
		}
	}
	return r.redactor.ScrubText(data)
}

func runSnapshotSafe(content func() ([]byte, error)) (data []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("snapshot panic: %v", r)
		}
	}()
	return content()
}

func writeAtomicFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	tmp, err := os.CreateTemp(dir, "."+base+".*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
