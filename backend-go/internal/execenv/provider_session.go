package execenv

// sessionProvider exports the session's setting file, state folder and the messages.jsonl
// of this run (design §5.3).
type sessionProvider struct{}

func (sessionProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "session",
		Variables: []VarSpec{
			{Name: "JAD_SESSION_FILE", Kind: VarPath, ManifestKey: "file", Description: "Session setting file."},
			{Name: "JAD_SESSION_STATE_DIR", Kind: VarPath, ManifestKey: "state_dir", Description: "Session state folder."},
			{Name: "JAD_MESSAGES_FILE", Kind: VarPath, ManifestKey: "messages_file", Description: "messages.jsonl of this run: the profile's, or the sub-agent's own transcript. Read-only for the helper."},
		},
	}
}

func (sessionProvider) Build(src Source, out *Builder) error {
	run := src.Run
	if run == nil {
		return nil
	}
	if run.SessionName != "" {
		out.Manifest("name", run.SessionName)
	}
	if run.Config != nil {
		out.Path("JAD_SESSION_FILE", run.Config.SettingPath)
		out.Path("JAD_SESSION_STATE_DIR", run.Config.StateDir)
	}
	out.Path("JAD_MESSAGES_FILE", run.MessagesPath())
	return nil
}
