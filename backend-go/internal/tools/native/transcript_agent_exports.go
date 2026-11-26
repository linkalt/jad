package native

// NewManifestSubagentManager returns a manager that holds the runs whose manifests are in the
// sub-agent storage directory, as the manifests record them, and nothing else. It only reads:
// it never writes or removes a manifest, marks a run lost or trims a run, so a process that
// is not the server can use it to find a run's transcript. An empty directory gives an empty
// manager.
func NewManifestSubagentManager(storageDir string) *SubagentManager {
	manager := NewSubagentManager()
	if storageDir == "" {
		return manager
	}
	for _, manifest := range newSubagentStore(storageDir, nil).load() {
		manager.runs[manifest.ID] = restoredSubagentRun(manifest, nil)
	}
	return manager
}
