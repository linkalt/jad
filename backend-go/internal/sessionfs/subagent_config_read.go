package sessionfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// SubagentConfigFile is the text that defines one sub-agent: Content is the agent.json of a
// folder agent, its prompt.md when the folder has no agent.json, or the one entry of an inline
// agent in its toolset file. Kind is "json", "markdown" or "text"; Content and Kind are empty
// when the definition cannot be read.
type SubagentConfigFile struct {
	Path    string
	Content []byte
	Kind    string
}

// ReadSubagentConfig reads the definition of agent from agent.SourcePath without changing
// anything. An inline agent lives in the toolset file that gives the subagent tool
// (native.subagent.agents.<name>); only its own entry is returned, never its siblings or the
// file's other tools. A missing file, or an inline entry the file no longer holds, gives the
// path with no content and no error.
func ReadSubagentConfig(agent NativeSubagentAgent) (SubagentConfigFile, error) {
	path := agent.SourcePath
	if path == "" {
		return SubagentConfigFile{}, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return SubagentConfigFile{Path: path}, nil
	}
	if err != nil {
		return SubagentConfigFile{}, fmt.Errorf("read sub-agent config %s: %w", path, err)
	}
	if agent.Dir != "" {
		return SubagentConfigFile{Path: path, Content: data, Kind: subagentConfigKind(path)}, nil
	}
	entry, found, err := inlineSubagentEntry(data, agent.Name)
	if err != nil {
		return SubagentConfigFile{}, fmt.Errorf("read sub-agent config %s: %w", path, err)
	}
	if !found {
		return SubagentConfigFile{Path: path}, nil
	}
	return SubagentConfigFile{Path: path, Content: entry, Kind: "json"}, nil
}

func subagentConfigKind(path string) string {
	lower := strings.ToLower(path)
	switch {
	case strings.HasSuffix(lower, ".json"):
		return "json"
	case strings.HasSuffix(lower, ".md"):
		return "markdown"
	}
	return "text"
}

// inlineSubagentEntry picks native.subagent.agents.<name> out of a toolset file.
func inlineSubagentEntry(data []byte, name string) (json.RawMessage, bool, error) {
	var file struct {
		Native struct {
			Subagent struct {
				Agents map[string]json.RawMessage `json:"agents"`
			} `json:"subagent"`
		} `json:"native"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, false, err
	}
	entry, ok := file.Native.Subagent.Agents[name]
	return entry, ok, nil
}
