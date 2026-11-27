package sessionfs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"jad/backend-go/internal/catalog"
)

// A profile's own files (docs/design_workspace_layout.md §13): its prompt documents, own models
// and own toolsets in W/.jad/profile-own/<category>/<name>, listed for profile_info's config.

// profileDocumentsFolder is the folder of the profile's own documents in its own folder:
// read-only to its sandboxed calls and hidden from other profiles when a sandbox is on.
const profileDocumentsFolder = "documents"

// ProfileDocument is one own document as config lists it.
type ProfileDocument struct {
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Revision string `json:"revision"`
}

// ownFileKind is a folder of the profile's own that config lists file by file: its documents,
// its own models and its own toolsets. They differ in the folder, the names and the size limit.
type ownFileKind struct {
	// folder is the folder below {profile_own}.
	folder string
	// suffix is left out of a file's name (an own model is named by its ID, without .json).
	suffix string
	// limit caps each file of the kind.
	limit int
	// parts turns a file's name into the path's segments below folder (kinds with a suffix).
	parts func(name string) ([]string, error)
}

var (
	ownDocumentKind = &ownFileKind{folder: profileDocumentsFolder, limit: maxPromptDocumentBytes}
	ownModelKind    = &ownFileKind{folder: profileModelsFolder, suffix: ".json", limit: maxInternalJSONFileBytes, parts: ownModelParts}
	ownToolsetKind  = &ownFileKind{folder: profileToolsetsFolder, suffix: ".json", limit: maxInternalJSONFileBytes, parts: ownToolsetParts}
)

// ownModelParts checks an own model ID (<category>/<name>, both catalog identifiers) and
// gives its file's segments below the models folder.
func ownModelParts(id string) ([]string, error) { return ownCatalogParts("own model", id) }

// ownToolsetParts is ownModelParts for an own toolset (phase 3c.3).
func ownToolsetParts(id string) ([]string, error) { return ownCatalogParts("own toolset", id) }

// ownCatalogParts checks the ID of an own catalog file (what: own model, own toolset).
func ownCatalogParts(what, id string) ([]string, error) {
	category, name, found := strings.Cut(id, "/")
	if !found {
		return nil, fmt.Errorf("an %s is named <category>/<name>", what)
	}
	if err := catalog.ValidateIdentifier(category); err != nil {
		return nil, fmt.Errorf("an %s's category %w", what, err)
	}
	if err := catalog.ValidateIdentifier(name); err != nil {
		return nil, fmt.Errorf("an %s's name %w", what, err)
	}
	return []string{category, name + ".json"}, nil
}

// ownFolder checks each folder from the real W/.jad down to
// W/.jad/profile-own/<category>/<name>/<folders...>, refusing a link or a file on the way: a
// link planted there could send a read of the profile's own files elsewhere. It returns the
// folder, or "" when it does not exist.
func ownFolder(workspace, profile string, folders []string) (string, error) {
	jad := filepath.Join(workspace, ".jad")
	current, err := filepath.EvalSymlinks(jad)
	if err != nil {
		return "", fmt.Errorf("the workspace folder %s: %w", jad, err)
	}
	category, name, found := strings.Cut(profile, "/")
	if !found || !filepath.IsLocal(category) || !filepath.IsLocal(name) || strings.Contains(name, "/") {
		return "", fmt.Errorf("%s is not a <category>/<name> profile", profile)
	}
	for _, part := range append([]string{profileOwnFolder, category, name}, folders...) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("%s is a link or not a folder; nothing of the profile's own is kept there", current)
		}
	}
	return current, nil
}

// listProfileDocuments lists the own files of kind of the profile whose own folder is own
// (W/.jad/profile-own/<category>/<name>): the regular files below the kind's folder reached
// without a link, with their sizes and revisions, for config. A document is named by its path
// below documents, an own model by its ID (<category>/<name>; other files are not listed).
func listProfileDocuments(own, profile string, kind *ownFileKind) ([]ProfileDocument, error) {
	workspace := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(own))))
	if filepath.Join(workspace, ".jad", profileOwnFolder, filepath.FromSlash(profile)) != filepath.Clean(own) {
		return nil, fmt.Errorf("%s is not the own folder of %s", own, profile)
	}
	folder, err := ownFolder(workspace, profile, []string{kind.folder})
	if err != nil || folder == "" {
		return []ProfileDocument{}, err
	}
	documents := []ProfileDocument{}
	err = filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == folder || !entry.Type().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(folder, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if kind.suffix != "" {
			id, isJSON := strings.CutSuffix(name, kind.suffix)
			if parts, err := kind.parts(id); !isJSON || err != nil || filepath.Join(parts...) != relative {
				return nil
			}
			name = id
		}
		contents, err := readRegularFile(path, int64(kind.limit))
		if err != nil {
			return err
		}
		documents = append(documents, ProfileDocument{Path: name, Size: int64(len(contents)), Revision: CatalogETag(contents)})
		return nil
	})
	return documents, err
}
