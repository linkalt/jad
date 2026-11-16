# sample/jad

File-shape examples (profiles, models, tools, MCP, sandboxes, sessions) and the catalog fixture that the Go tests copy.
The sample directory is not itself a configured workspace. JAD can start from any directory using a workspace configured in the invocation-local or fallback global settings; see `docs/design_workspace_layout.md` for discovery and start selection.
`sample/workspace-layout` holds the examples for the global side (a remote binding and its key file), not a whole workspace.
