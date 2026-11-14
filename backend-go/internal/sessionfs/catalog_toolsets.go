package sessionfs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"jad/backend-go/internal/catalog"
)

// validateToolsetFile applies what the loader applies to a toolset a run uses: the strict
// file shape, the MCP servers it names, and the same normalizers that read a session's
// tools, hooks and MCP list. The toolset is composed into a scratch session in an empty
// directory, so no tool storage or file of a real session is read or created.
func validateToolsetFile(layout Layout, roots []Root, path string, data []byte) error {
	var toolset layoutToolsetFile
	if err := parseLayoutFile(path, data, &toolset); err != nil {
		return err
	}
	if toolset.SchemaVersion != 0 && toolset.SchemaVersion != 1 {
		return configError("%s: unsupported schema_version %d", path, toolset.SchemaVersion)
	}
	return validateLayoutToolset(layout, roots, path, toolset)
}

// validateLayoutToolset applies the toolset rules to a decoded toolset: it is composed into a
// scratch session, whose settings must load. An own toolset (phase 3c.3) is judged composed with
// its base, the way the profile's load applies it.
func validateLayoutToolset(layout Layout, roots []Root, path string, toolset layoutToolsetFile) error {
	scratch, err := os.MkdirTemp("", "jad-toolset-check-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(scratch) }()

	cwd, _ := json.Marshal(scratch)
	paths := json.RawMessage(`{"profiles":{"toolset-check":{}},"active_profile":"toolset-check"}`)
	setting := map[string]json.RawMessage{"schema_version": json.RawMessage("1"), "cwd": cwd, "paths": paths}
	compose := &layoutCompose{layout: layout}
	if err := compose.applyToolset(setting, toolset, path, nil); err != nil {
		return err
	}
	globalRoot := ""
	if len(roots) > 0 {
		globalRoot = roots[0].GlobalJadRoot
	}
	// A workspace toolset reads its relative paths from W/.jad, as a session of the workspace
	// does; a global one has them made absolute from G by applyToolset.
	base := globalRoot
	if layout.Workspace != "" {
		base = filepath.Join(layout.Workspace, ".jad")
	}
	location := Location{SessionID: "toolset-check", Root: Root{GlobalJadRoot: base, Layout: &Layout{State: scratch}}}
	_, err = loadSessionSettingsFrom(location, setting, path, base, "", "")
	return err
}

func toolsetRefMatches(ref, id string) bool {
	return ref == id || !ownReference(ref) && strings.HasSuffix(ref, ":"+id)
}

func isDeletedToolsetEntry(entry catalog.Entry, id, path string) bool {
	if path != "" {
		return entry.Path == path
	}
	return entry.ID() == id
}

func patternMatchesDeletedID(ref, id, deletedScope string) bool {
	category, name, ok := strings.Cut(id, "/")
	if !ok {
		return false
	}
	scope := deletedScope
	if scope == "" {
		if prefix, _, scoped := strings.Cut(ref, ":"); scoped {
			scope = prefix
		}
	}
	single := (&catalog.Catalog{}).With(catalog.Entry{Category: category, Name: name, Scope: scope})
	_, err := single.Match(ref)
	return err == nil
}

// toolsetPatternMatchesTarget reports whether pattern ref counts as a user of the toolset (id,
// path) being deleted (T-013 D7): it matches the deleted toolset in shared and no other
// shared-scope toolset file (honoring its scope prefix) matches it. Own (profile-scoped)
// toolsets are never in shared and never count as other matches. When shared.Match errors
// (ambiguous, malformed, already no match), it refuses on the safe side if the pattern still
// matches the deleted toolset's ID (scope prefix honored).
func toolsetPatternMatchesTarget(shared *catalog.Catalog, ref, id, path, deletedScope string) bool {
	if ownReference(ref) {
		return false
	}
	matches, err := shared.Match(ref)
	if err == nil {
		matchedDeleted := false
		matchedOther := false
		for _, entry := range matches {
			if isDeletedToolsetEntry(entry, id, path) {
				matchedDeleted = true
			} else {
				matchedOther = true
			}
		}
		return matchedDeleted && !matchedOther
	}
	return patternMatchesDeletedID(ref, id, deletedScope)
}

func toolsetListUserReason(shared *catalog.Catalog, refs []string, id, path, deletedScope string) (used bool, pattern string) {
	if slices.ContainsFunc(refs, func(ref string) bool {
		return !catalog.IsPattern(ref) && toolsetRefMatches(ref, id)
	}) {
		return true, ""
	}
	for _, ref := range refs {
		if catalog.IsPattern(ref) && toolsetPatternMatchesTarget(shared, ref, id, path, deletedScope) {
			return true, ref
		}
	}
	return false, ""
}

// toolsetUsers lists the profiles whose toolset needs id and the shared toolsets whose
// native.load_tool.toolset needs id: they stop resolving when the file at path is removed. A
// profile or toolset file that cannot be read (or has malformed load_tool.toolset) is not
// counted. A pattern counts only when deleting this file leaves it matching nothing among
// shared scopes (T-013 D7). A profile one of whose own toolsets is based on the file counts
// too (phase 3c.3, decider 3c C4), in this workspace only; own toolsets refuse
// load_tool.toolset, so they need no scan.
func toolsetUsers(layout Layout, id, path string) ([]string, error) {
	profiles, err := catalog.Scan("profile", layout.Profiles)
	if err != nil {
		return nil, configError("%v", err)
	}
	var users []string
	// One memo for every profile and the toolset-catalog scan: shared folders are scanned once.
	scans := NewCatalogScans()
	scopes, err := scans.scanScopeList("toolset", layout.Tools, layout.WorkspaceTools)
	if err != nil {
		return nil, configError("%v", err)
	}
	shared := catalog.MergeScopes("toolset", scopes...)
	deletedScope := ""
	if path != "" {
		for _, scope := range scopes {
			if scope.Catalog == nil {
				continue
			}
			if slices.ContainsFunc(scope.Catalog.Entries(), func(entry catalog.Entry) bool {
				return entry.Path == path
			}) {
				deletedScope = scope.Name
				break
			}
		}
	}
	for _, entry := range profiles.Entries() {
		if path != "" {
			own, err := layout.profileToolsets(scans, entry.ID())
			if err != nil {
				return nil, configError("%v", err)
			}
			if base := own.basedOn(path); base != "" {
				users = append(users, entry.ID()+" (its own toolset "+base+" is based on it)")
				continue
			}
		}
		var profile layoutProfileFile
		if err := readLayoutFile(entry.Path, &profile); err != nil {
			continue
		}
		// A scope-prefixed reference counts too (it may name this file; refusing is the safe
		// side); a profile: reference names an own toolset, never this file.
		if used, pattern := toolsetListUserReason(shared, profile.Toolset, id, path, deletedScope); used {
			if pattern == "" {
				users = append(users, entry.ID())
			} else {
				users = append(users, fmt.Sprintf("%s (its toolset pattern %q matches only this)", entry.ID(), pattern))
			}
		}
	}
	for _, scope := range scopes {
		if scope.Catalog == nil {
			continue
		}
		for _, entry := range scope.Catalog.Entries() {
			if path != "" && entry.Path == path {
				continue
			}
			var toolset layoutToolsetFile
			if err := readLayoutFile(entry.Path, &toolset); err != nil {
				continue
			}
			raw, hasLoadTool := toolset.Native[LoadToolName]
			if !hasLoadTool {
				continue
			}
			extraIDs, err := loadToolToolsetIDs(raw, entry.Path)
			if err != nil {
				continue
			}
			if used, pattern := toolsetListUserReason(shared, extraIDs, id, path, deletedScope); used {
				if pattern == "" {
					users = appendNewStrings(users, toolsetUserPrefix+entry.ID()+" (its load_tool.toolset lists it)")
				} else {
					users = appendNewStrings(users, fmt.Sprintf("%s%s (its load_tool.toolset pattern %q matches only this)", toolsetUserPrefix, entry.ID(), pattern))
				}
			}
		}
	}
	return users, nil
}
