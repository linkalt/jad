package execenv

import "jad/backend-go/internal/sessionfs"

// workspaceProvider exports the JAD folders and setting files of the run's workspace
// (design §5.2) and the catalog folders in the manifest.
type workspaceProvider struct{}

func (workspaceProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "workspace",
		Variables: []VarSpec{
			{Name: "JAD_GLOBAL_DIR", Kind: VarPath, ManifestKey: "global_dir", Description: "Global JAD folder (G)."},
			{Name: "JAD_GLOBAL_FILE", Kind: VarPath, ManifestKey: "global_file", Description: "Global setting file; unset when there is none."},
			{Name: "JAD_WORKSPACE_DIR", Kind: VarPath, ManifestKey: "dir", Description: "JAD workspace folder (W, the owner of .jad); unset outside the workspace layout."},
			{Name: "JAD_WORKSPACE_FILE", Kind: VarPath, ManifestKey: "file", Description: "Workspace setting file (W/.jad/workspace.json)."},
			{Name: "JAD_WORK_ROOT", Kind: VarPath, ManifestKey: "work_root", Description: "Folder this run works in; the worktree under isolation."},
		},
	}
}

func (workspaceProvider) Build(src Source, out *Builder) error {
	var layout *sessionfs.Layout
	if src.Run != nil {
		layout = src.Run.Layout
	}
	if layout != nil {
		out.Path("JAD_GLOBAL_DIR", layout.GlobalDir)
		out.Path("JAD_GLOBAL_FILE", layout.RootSetting)
		out.Path("JAD_WORKSPACE_DIR", layout.Workspace)
		out.Path("JAD_WORKSPACE_FILE", layout.WorkspaceSetting)

		catalogs := make(map[string]PathEntry, 4)
		for _, catalog := range []struct{ key, path string }{
			{"profiles", layout.Profiles},
			{"models", layout.Models},
			{"tools", layout.Tools},
			{"mcp", layout.MCP},
		} {
			if entry, ok := out.InspectPath(catalog.path); ok {
				catalogs[catalog.key] = entry
			}
		}
		if len(catalogs) > 0 {
			out.Manifest("catalogs", catalogs)
		}
	}
	out.Path("JAD_WORK_ROOT", src.WorkRoot)
	return nil
}
