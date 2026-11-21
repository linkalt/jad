package sessionfs

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"jad/backend-go/internal/catalog"
	"jad/backend-go/internal/promptcache"
	"jad/backend-go/internal/providerprotocol"
)

// Cache profiles are files <catalogs.cache>/<name>.json, each one prompt-cache strategy a model
// names with cache_profile (docs: prompt cache profiles). The names standard and disabled are
// built in and belong to no file.

// CacheProfileFileSuffix ends the file name of a cache profile.
const CacheProfileFileSuffix = ".json"

// cacheEnv says how one model load resolves cache_profile.
type cacheEnv struct {
	// Dir is the cache profile folder (Layout.Cache); empty means there is none (a caller
	// without a layout), where only the built-in names resolve.
	Dir string
	// Skip checks the name's syntax only: no folder is read and no profile is returned.
	Skip bool
}

// scanCacheProfiles reads the flat profile folder: the names of its profiles, sorted, and the
// .json files left out because their name is not an identifier ("fast (1).json") or is a
// built-in name (standard, disabled). Every file of this folder is meant to be a profile, so
// such a file is a misnamed profile; it is never read. Hidden files, other suffixes and folders
// are ignored without a word. A missing or unreadable folder has no profiles.
func scanCacheProfiles(dir string) (names []string, skipped []catalog.Skipped) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), CacheProfileFileSuffix)
		if !ok || strings.HasPrefix(entry.Name(), ".") || entry.IsDir() {
			continue
		}
		if err := catalog.ValidateIdentifier(name); err != nil {
			skipped = append(skipped, catalog.Skipped{Path: filepath.Join(dir, entry.Name()), Reason: fmt.Sprintf("name %s", err)})
			continue
		}
		if promptcache.ReservedName(name) {
			skipped = append(skipped, catalog.Skipped{Path: filepath.Join(dir, entry.Name()), Reason: "name is built in"})
			continue
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names, skipped
}

// ListCacheProfiles returns the names of the cache profiles in dir, sorted.
func ListCacheProfiles(dir string) []string {
	names, _ := scanCacheProfiles(dir)
	return names
}

// cacheSuggestion is the end of the error for a profile that is not in the folder.
func cacheSuggestion(name string, names []string) string {
	if len(names) == 0 {
		return " (the folder holds no profile)"
	}
	if closest, distance := closestToolKey(name, names); closest != "" && distance <= 2 {
		return "; did you mean " + closest + "?"
	}
	return " (profiles: " + strings.Join(names, ", ") + ")"
}

// cacheSkippedNote names the profile files a folder holds under a name that cannot be used, for
// the error of a profile that is not there: the copy "fast (1).json" is the likely reason.
func cacheSkippedNote(dir string) string {
	_, skipped := scanCacheProfiles(dir)
	if len(skipped) == 0 {
		return ""
	}
	names := make([]string, len(skipped))
	for i, item := range skipped {
		names[i] = filepath.Base(item.Path)
	}
	return "; files left out for their names (rename them): " + strings.Join(names, ", ")
}

// resolveCacheProfile resolves a model's cache_profile. "" and the built-in names need no
// folder and read nothing. A custom name must be a flat identifier; its file is
// <env.Dir>/<name>.json, parsed with promptcache.ParseProfile. path is that file, returned
// even when it is missing or invalid (the caller stamps it so that creating or editing it
// reloads the sessions); "" for a built-in. With env.Skip only the name's syntax is checked.
func resolveCacheProfile(name string, env cacheEnv, where string) (profile promptcache.Profile, path string, err error) {
	if builtin, ok := promptcache.Builtin(name); ok {
		return builtin, "", nil
	}
	if strings.ContainsAny(name, `/\`) {
		return promptcache.Profile{}, "", configError("%s: cache profile %q: profiles are flat files <folder>/<name>.json; a sub-folder is not allowed", where, name)
	}
	if err := catalog.ValidateIdentifier(name); err != nil {
		return promptcache.Profile{}, "", configError("%s: cache profile name %v", where, err)
	}
	if env.Skip {
		return promptcache.Profile{}, "", nil
	}
	if env.Dir == "" {
		return promptcache.Profile{}, "", configError("%s: cache profile %q: no cache profile folder (catalogs.cache)", where, name)
	}
	path = filepath.Join(env.Dir, name+CacheProfileFileSuffix)
	contents, err := readRegularFile(path, maxInternalJSONFileBytes)
	if errors.Is(err, os.ErrNotExist) {
		return promptcache.Profile{}, path, configError("%s: cache profile %q is not in %s%s%s", where, name, env.Dir, cacheSuggestion(name, ListCacheProfiles(env.Dir)), cacheSkippedNote(env.Dir))
	}
	if err != nil {
		return promptcache.Profile{}, path, configError("%s: could not be read: %v", path, err)
	}
	profile, err = promptcache.ParseProfile(path, contents)
	if err != nil {
		return promptcache.Profile{}, path, configError("%v", err)
	}
	return profile, path, nil
}

// checkCacheForModel judges the profile against one model: its api, and the hand-written
// request.prompt_cache_options, request.cache_control (Responses) or extra_body.cache_control
// (anthropic) the profile would manage, and the OpenRouter target (provider label or base_url)
// whose Responses cache has no implicit mode (promptcache.ValidateModel). settings is the
// model's protocol settings object.
func checkCacheForModel(profile promptcache.Profile, api string, request, settings json.RawMessage, provider, baseURL, modelName string) error {
	var requestFields map[string]json.RawMessage
	if len(bytes.TrimSpace(request)) > 0 {
		_ = json.Unmarshal(request, &requestFields)
	}
	set := func(key string) bool {
		raw, ok := requestFields[key]
		return ok && string(bytes.TrimSpace(raw)) != "null"
	}
	check := promptcache.ModelCheck{
		API:                      api,
		RawPromptCacheOptions:    set("prompt_cache_options"),
		RawResponsesCacheControl: api == promptcache.APIResponses && set("cache_control"),
		OpenRouter:               promptcache.IsOpenRouterTarget(provider, baseURL),
	}
	if descriptor, ok := providerprotocol.Lookup(api); ok && descriptor.RawCacheControl != nil {
		check.RawAnthropicCacheControl = descriptor.RawCacheControl(settings, baseURL, modelName)
	}
	return promptcache.ValidateModel(profile, check)
}

// cacheModel is one model file that names a cache profile.
type cacheModel struct {
	id       string
	api      string
	request  json.RawMessage
	settings json.RawMessage
	provider string
	baseURL  string
	name     string
}

// modelsNamingCacheProfile lists the model files of every user's shared and workspace model
// folders that name profile name as their cache_profile. Each folder is scanned on its own, so
// one name found in both scopes cannot hide the others; a file that cannot be read or is not
// a model object is the model rules' to report, not counted here.
func modelsNamingCacheProfile(layout Layout, roots []Root, name string) []cacheModel {
	var found []cacheModel
	seen := map[string]bool{}
	for _, user := range layout.usersOf(roots) {
		for _, dir := range []string{user.layout.Models, user.layout.WorkspaceModels} {
			if dir == "" || seen[dir] {
				continue
			}
			seen[dir] = true
			entries, err := catalog.Scan("model", dir)
			if err != nil {
				continue
			}
			for _, entry := range entries.Entries() {
				if model, ok := readCacheModel(entry, name); ok {
					found = append(found, model)
				}
			}
		}
	}
	return found
}

func readCacheModel(entry catalog.Entry, profile string) (cacheModel, bool) {
	data, err := readRegularFile(entry.Path, maxInternalJSONFileBytes)
	if err != nil {
		return cacheModel{}, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil {
		return cacheModel{}, false
	}
	var named string
	// Trimmed as the model loader reads it (stringField).
	if json.Unmarshal(fields["cache_profile"], &named) != nil || strings.TrimSpace(named) != profile {
		return cacheModel{}, false
	}
	model := cacheModel{id: entry.ID(), request: json.RawMessage(`{}`)}
	_ = json.Unmarshal(fields["model"], &model.name)
	// The provider label as the model loader reads it (default openai).
	model.provider = stringFieldOr(fields, "provider", "openai")
	if raw, ok := fields["request"]; ok && string(bytes.TrimSpace(raw)) != "null" {
		model.request = raw
	}
	if raw, ok := fields["base_url"]; ok {
		var baseURL string
		if json.Unmarshal(raw, &baseURL) == nil {
			model.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
		}
	}
	api, settings, err := modelAPIFields(fields, entry.Path, model.baseURL)
	if err != nil {
		return cacheModel{}, false
	}
	model.api, model.settings = api, settings
	return model, true
}

// validateCacheProfileFile applies what the loader applies to a cache profile file, and checks
// that every model naming the profile still loads with it: an edit cannot make a model's api
// or its hand-written cache settings incompatible with the profile.
func validateCacheProfileFile(layout Layout, roots []Root, path string, data []byte) error {
	profile, err := promptcache.ParseProfile(path, data)
	if err != nil {
		return configError("%v", err)
	}
	for _, model := range modelsNamingCacheProfile(layout, roots, profile.Name) {
		if err := checkCacheForModel(profile, model.api, model.request, model.settings, model.provider, model.baseURL, model.name); err != nil {
			return configError("%s: model %s would stop loading: %v", path, model.id, err)
		}
	}
	return nil
}

// cacheProfileUsers names the models that name cache profile name, so it cannot be deleted
// from under them.
func cacheProfileUsers(layout Layout, roots []Root, name string) ([]string, error) {
	var users []string
	for _, model := range modelsNamingCacheProfile(layout, roots, name) {
		users = appendNewStrings(users, "model "+model.id)
	}
	return users, nil
}

// checkCacheFolder reports the files of the cache profile folder the loader leaves out for
// their names and every profile it would refuse, with the rules a write applies (models are
// checked with the models).
func (r *CheckReport) checkCacheFolder(layout Layout, roots []Root) {
	dir := layout.Cache
	if dir == "" || r.seenFolders[dir] {
		return
	}
	if r.seenFolders == nil {
		r.seenFolders = map[string]bool{}
	}
	r.seenFolders[dir] = true
	// Every workspace's models count, as for a delete in the global scope.
	global := layout
	global.scope = scopeGlobal
	global.scopeUsers = nil
	for _, root := range roots {
		if root.Layout != nil {
			global.scopeUsers = append(global.scopeUsers, scopeUser{layout: *root.Layout, roots: []Root{root}})
		}
	}
	names, skipped := scanCacheProfiles(dir)
	for _, item := range skipped {
		r.Checked++
		r.add("cache", item.Path, fmt.Errorf("cache catalog: file %s left out: %s", item.Path, item.Reason))
	}
	for _, name := range names {
		r.Checked++
		path := filepath.Join(dir, name+CacheProfileFileSuffix)
		data, err := readRegularFile(path, maxInternalJSONFileBytes)
		if err == nil {
			err = validateCacheProfileFile(global, roots, path, data)
		} else {
			err = configError("%s: could not be read: %v", path, err)
		}
		if err != nil {
			r.add("cache", name, err)
		}
	}
}
