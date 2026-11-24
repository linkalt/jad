# JSON Schemas

The JSON Schema (draft 2020-12) files of every JAD configuration file, one folder per area.
Every schema keeps its bare file name as its `$id` (`setting.schema.json`), whatever its folder.
A `$ref` to a schema in the same folder is the bare file name; a `$ref` to another folder is
relative to the file (`../settings/setting.schema.json#/$defs/layout_settings`). The Go tests
compile the files from disk (`internal/sessionfs/schemes_organization_test.go` checks the layout),
and the catalog editor in `frontend_new` loads every `*.json` below this folder.

| Folder | Schema | Describes |
|---|---|---|
| `settings/` | `setting.schema.json` | `setting.json`: session settings, and the shared `$defs` (`layout_settings`, `sandbox_fields`) other schemas reference |
| | `root-setting.schema.json` | Shared definitions of `global.json` and `workspace.json` settings (`server`, `cli`, `libraries`, `defaults`); not a file of its own |
| | `global.schema.json` | `G/global.json` (workspace layout) |
| | `workspace.schema.json` | `W/.jad/workspace.json` (workspace layout) |
| | `session.schema.json` | A session file, `<root>/<id>.json` |
| `profiles/` | `profile.schema.json` | A profile, `<.jad>/profiles/<cat>/<name>.json` |
| | `profile-model.schema.json` | A profile's own model, `profile-own/<cat>/<name>/models/...` |
| | `profile-toolset.schema.json` | A profile's own toolset, `profile-own/<cat>/<name>/tools/...` |
| `models/` | `model.schema.json` | A model/provider file |
| | `anthropic-adapter.schema.json` | The Anthropic adapter settings inside a model file |
| | `gemini-interactions.schema.json` | The Gemini Interactions adapter settings inside a model file |
| | `cache-profile.schema.json` | A cache profile, `<catalogs.cache>/<name>.json` |
| `tools/` | `toolset.schema.json` | A shared toolset, `<.jad>/tools/<cat>/<name>.json` |
| | `agent.schema.json` | A subagent folder's `agent.json` |
| | `mcp-server.schema.json` | An MCP server entry |
| | `plugin.schema.json` | A plugin's `plugin.json` |
| `remotes/` | `remote.schema.json` | A remote entry, `<remotes folder>/<name>.json` |
| `remotes/` | `tokens.schema.json` | The remote API token table, `server.remote_api.tokens_file` |
| | `remote-key.schema.json` | A remote key, `G/auth/keys/<key>.json` |
| `sandbox/` | `sandbox.schema.json` | A sandbox template, `<catalogs.sandbox>/<name>.json` |
| `eval/` | `eval-suite.schema.json` | A `jad eval` suite |

To add a schema, put it in the folder of its area, give it `$schema`, a `$id` equal to its file
name and a `title`, and add it to `organizedSchemes` in the layout test.
