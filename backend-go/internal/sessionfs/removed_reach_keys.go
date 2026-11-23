package sessionfs

// Tool-owned reach policy keys (T-071). What a profile, session or workspace lets another
// profile, session, workspace or server do is the target's own `access` setting (access_policy.go),
// and the remote servers a session uses are its remote_keys plus the binding's remote.access; no
// tool setting decides either. The keys below used to; a file that still sets one fails to load
// with a message that says where the setting went.

const (
	removedReachAccessHint  = "the target decides who may reach it: set access (none, session, workspace, local or open) in global.json, workspace.json, the session file or the profile file"
	removedReachRemotesHint = "the remote servers a session uses are the bindings of its remote_keys (workspace.json, the session file or the profile file); close a binding for everyone with remote.access \"none\" in G/remotes/<name>.json"
	removedReachDenyHint    = "put the rule in profile_message.deny of global.json or workspace.json, and let the target decide with access"
)

var removedReachKeys = map[string]map[string]string{
	"tools.native.profile_message":   {"deny": removedReachDenyHint, "remotes": removedReachRemotesHint},
	"tools.native.subagent":          {"remotes": removedReachRemotesHint},
	"tools.extension.profile_info":   removedReachToolKeys(),
	"tools.extension.transcript":     removedReachToolKeys(),
	"tools.extension.transcripts":    removedReachToolKeys(),
	"tools.extension.profile_action": {"allow_other_sessions": removedReachAccessHint, "allow_other_profiles": removedReachAccessHint},
}

// removedReachToolKeys are the keys the read tools (profile_info, transcript, transcripts) lost.
func removedReachToolKeys() map[string]string {
	return map[string]string{
		"allow_other_sessions": removedReachAccessHint,
		"allow_other_profiles": removedReachAccessHint,
		"allow_remote":         removedReachRemotesHint,
		"remotes":              removedReachRemotesHint,
	}
}

// rejectRemovedReachKey is the config error for a removed reach key of section, nil for any
// other key.
func rejectRemovedReachKey(settingPath, section, key string) error {
	hint, removed := removedReachKeys[section][key]
	if !removed {
		return nil
	}
	return configError("%s: %s.%s was removed; %s", settingPath, section, key, hint)
}
