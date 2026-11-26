package execenv

import "slices"

// sessionProvider exports the session's setting file, state folder, the messages.jsonl of this
// run, the profile's backup transcript and sub-agent run-state folder (design §5.3), and the
// sub-agent agent definition folders. The backup and the run-state folder belong to the
// profile, so a sub-agent run does not get them; the agent folders are set for both.
type sessionProvider struct{}

func (sessionProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "session",
		Variables: []VarSpec{
			{Name: "JAD_SESSION_FILE", Kind: VarPath, ManifestKey: "file", Description: "Session setting file."},
			{Name: "JAD_SESSION_STATE_DIR", Kind: VarPath, ManifestKey: "state_dir", Description: "Session state folder."},
			{Name: "JAD_MESSAGES_FILE", Kind: VarPath, ManifestKey: "messages_file", Description: "messages.jsonl of this run: the profile's, or the sub-agent's own transcript. Read-only for the helper."},
			{Name: "JAD_MESSAGES_BACKUP_FILE", Kind: VarPath, ManifestKey: "messages_backup_file", Description: "Backup transcript of the profile (messages.backup.jsonl, configured storage); unset in a sub-agent run, when none is configured, or when it does not exist."},
			{Name: "JAD_SUBAGENTS_DIR", Kind: VarPathList, ManifestKey: "subagents_dir", Description: "Sub-agent agent definition folders in load order (global, workspace, then configured agents_dir); only existing readable ones. Unset when sub-agents are not configured."},
			{Name: "JAD_SUBAGENTS_STATE_DIR", Kind: VarPath, ManifestKey: "subagents_state_dir", Description: "Folder holding one transcript folder per sub-agent run of the profile and its .runs manifests; unset in a sub-agent run or when sub-agent storage is not configured."},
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
	if run.Config != nil && run.Config.NativeSubagent != nil {
		dirs := run.Config.NativeSubagent.ConfiguredAgentDirs
		if len(dirs) == 0 {
			dirs = run.Config.NativeSubagent.AgentDirs
		}
		out.PathList("JAD_SUBAGENTS_DIR", slices.Clone(dirs))
	}
	if run.Subagent == nil && run.Config != nil {
		out.Path("JAD_MESSAGES_BACKUP_FILE", run.Config.StoragePaths.MessagesBackup)
		if run.Config.NativeSubagent != nil {
			out.Path("JAD_SUBAGENTS_STATE_DIR", run.Config.NativeSubagent.StorageDir)
		}
	}
	return nil
}
