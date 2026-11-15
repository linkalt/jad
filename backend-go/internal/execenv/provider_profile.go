package execenv

import (
	"encoding/json"

	"jad/backend-go/internal/sessionfs"
)

// profileProvider exports the owning profile's files and the effective settings snapshot
// (design §5.4). A sub-agent run reports its owning profile too.
type profileProvider struct{}

func (profileProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "profile",
		Variables: []VarSpec{
			{Name: "JAD_PROFILE_FILE", Kind: VarPath, ManifestKey: "file", Description: "Profile file."},
			{Name: "JAD_PROFILE_DIR", Kind: VarPath, ManifestKey: "dir", Description: "Profile private folder."},
			{Name: "JAD_PROFILE_DATA_DIR", Kind: VarPath, ManifestKey: "data_dir", Description: "Profile working data folder."},
			{Name: "JAD_SETTINGS_FILE", Kind: VarSnapshot, ManifestKey: "settings_snapshot", Description: "Snapshot of the effective merged settings (redacted); the manifest lists each setting layer and its file."},
		},
	}
}

// settingLayerEntry is one setting layer in the manifest; File is absent for a layer that
// has no file.
type settingLayerEntry struct {
	Name string     `json:"name"`
	File *PathEntry `json:"file,omitempty"`
}

func (profileProvider) Build(src Source, out *Builder) error {
	run := src.Run
	if run == nil {
		return nil
	}
	if run.ProfileKey != "" {
		out.Manifest("key", run.ProfileKey)
	}
	config := run.Config
	if config == nil {
		return nil
	}
	out.Path("JAD_PROFILE_FILE", config.ProfilePath)
	out.Path("JAD_PROFILE_DIR", config.ProfileOwnDir)
	out.Path("JAD_PROFILE_DATA_DIR", config.ProfileDataDir)

	if sources := config.SettingSources; sources != nil {
		if layers := settingLayerEntries(run.Layout, sources.Layers, out); len(layers) > 0 {
			out.Manifest("setting_layers", layers)
		}
		effective := sources.Effective
		if effective == nil {
			effective = map[string]json.RawMessage{}
		}
		out.Snapshot("JAD_SETTINGS_FILE", "settings.json", func() ([]byte, error) {
			raw, err := json.Marshal(effective)
			if err != nil {
				return nil, err
			}
			return src.RedactJSON(raw)
		})
	}

	if tools := config.ProfileTools; tools.Restricted {
		entry := map[string]any{"deny": append([]string{}, tools.Deny...)}
		if tools.HasAllow {
			// An allow list that is present and empty hides every tool, so it is kept.
			entry["allow"] = append([]string{}, tools.Allow...)
		}
		out.Manifest("tools", entry)
	}
	return nil
}

// settingLayerEntries lists the layers in merge order, each with its file when that file
// exists. The workspace layer is listed only when the layout has a workspace setting file,
// so a session without workspace layer values (the global-scope layout copy keeps the
// workspace layer's file) never names one.
func settingLayerEntries(layout *sessionfs.Layout, layers []sessionfs.SettingLayer, out *Builder) []settingLayerEntry {
	entries := make([]settingLayerEntry, 0, len(layers))
	for _, layer := range layers {
		if layer.Name == sessionfs.SettingLayerWorkspace && (layout == nil || layout.WorkspaceSetting == "") {
			continue
		}
		entry := settingLayerEntry{Name: layer.Name}
		if file, ok := out.InspectPath(layer.File); ok {
			entry.File = &file
		}
		entries = append(entries, entry)
	}
	return entries
}
