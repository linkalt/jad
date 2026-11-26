# execenv: the JAD execution environment of `exec`

Inline `exec` code and every saved helper it calls (same-interpreter `fn.<name>`, PATH shell
helpers, cross-language subprocesses, helper-to-helper chains) inherit informational `JAD_*`
environment variables. They point at the real configuration files and at launch-time snapshots
of what is in force, not at names: model aliases such as `mine/tutapaka@high` mean nothing
outside JAD. Start from `$JAD_CONTEXT_FILE`: it lists everything, including every registered
variable and whether it is set in this call (`"variables"`).

The environment is **optional and informational**. It grants no permission and proves none.
`exec` never fails, waits, or changes because of it (D8).

Design: `tmp/design_exec_environment.md` (sections cited below as §n).

## Contract principles

1. **Path first.** An entity that has a file is exported as an absolute path. Plain values are
   used only for facts without a file (agent kind, depth, plan mode, reasoning effort).
2. **Source and resolved.** A source path is the live config file (what is configured). A
   snapshot file states what is in force for this call (what is running), so a helper never
   re-implements layering, base composition, toolset merging, or filtering.
3. **One manifest.** `JAD_CONTEXT_FILE` holds everything: labels (names, IDs, aliases) next to
   their paths, lists, and paths that are unreadable.
4. **Sandbox-visible (D4).** A path the launched process cannot read under the call's effective
   sandbox (the `read_only` or plan-mode form when that is what runs) is **unset**. The manifest
   still records it as `{"path": "...", "readable": false}`. No copy is made.
5. **Launch-time snapshot.** Values are fixed when the code starts. Later edits to source files
   do not change variables or snapshots.
6. **Informational, not authorization.**
7. **Best effort.** A failure to compute a value or write a file only removes that information.
8. **A set variable is trustworthy.** A set path variable names a file or folder that exists
   and is complete. Missing information shows up as an unset variable, never a dangling path.

Conventions: all paths are absolute; path lists use the OS path-list separator (`:` on Unix,
`;` on Windows); booleans are `1`/`0`; an unavailable value is unset, never empty or `null`.

## Variable catalog

Each group is one provider of `Providers` (explicit, ordered list in `execenv.go`). The test
`TestREADMECatalogMatchesRegistry` requires every table row below to match the registry in both
directions (name and kind), so this section cannot drift from the code.

Kinds: `path` (one path), `path_list` (OS-joined paths), `value` (plain text), `snapshot` (a
file in the scratch directory written at launch or standby handover).

### Core

| Variable | Kind | Value |
|---|---|---|
| `JAD_ENV_VERSION` | value | Contract version, `3`. Additive changes keep it; renaming, removing, or changing a meaning bumps it. |
| `JAD_CONTEXT_FILE` | snapshot | Manifest JSON (`context.json`) in the scratch directory. Unset only if the manifest could not be written. |

### Workspace

| Variable | Kind | Value |
|---|---|---|
| `JAD_GLOBAL_DIR` | path | Global JAD folder (G). |
| `JAD_GLOBAL_FILE` | path | Global setting file; unset when there is none. |
| `JAD_WORKSPACE_DIR` | path | JAD workspace folder (W, owner of `.jad`); unset outside the workspace layout. |
| `JAD_WORKSPACE_FILE` | path | Workspace setting file (`W/.jad/workspace.json`). |
| `JAD_WORK_ROOT` | path | Folder this run works in; the worktree under isolation (W stays in `JAD_WORKSPACE_DIR`). |

### Session

| Variable | Kind | Value |
|---|---|---|
| `JAD_SESSION_FILE` | path | Session setting file. |
| `JAD_SESSION_STATE_DIR` | path | Session state folder. |
| `JAD_MESSAGES_FILE` | path | `messages.jsonl` of this run: the profile's (honoring a configured `messages` path) or the subagent's own transcript. Read-only for the helper; see "messages.jsonl visibility". |
| `JAD_MESSAGES_BACKUP_FILE` | path | Backup transcript of the profile (`messages_backup` storage path). Unset in a subagent run (it has no backup), when none is configured, or when the file does not exist. |
| `JAD_SUBAGENTS_DIR` | path_list | Subagent agent definition folders in load order (`<global>/subagents`, `<workspace>/.jad/subagents`, then configured `agents_dir`); only existing, readable folders. Set for profile and subagent runs; unset when subagents are not configured or none exists. |
| `JAD_SUBAGENTS_STATE_DIR` | path | Folder with one transcript folder per subagent run of the profile, plus `.runs/` manifests (`NativeSubagent` storage). Unset in a subagent run or when subagent storage is not configured. |

### Profile (the owning profile, also inside a subagent)

| Variable | Kind | Value |
|---|---|---|
| `JAD_PROFILE_FILE` | path | Profile file. |
| `JAD_PROFILE_DIR` | path | Profile private folder. |
| `JAD_PROFILE_DATA_DIR` | path | Profile working data folder. |
| `JAD_SETTINGS_FILE` | snapshot | Effective merged settings (redacted). The manifest lists each layer and its file. |

### Subagent (unset in a profile run)

| Variable | Kind | Value |
|---|---|---|
| `JAD_SUBAGENT_SOURCE` | path | Agent folder, or the setting file that defines an inline agent. |
| `JAD_SUBAGENT_RUN_DIR` | path | This run's own folder (the child's transcript directory), unique per run. |
| `JAD_SUBAGENT_FILE` | snapshot | Effective agent definition: description, model, tools allow/deny, toolsets, limits, isolation, sandbox (redacted). |
| `JAD_SUBAGENT_DEPTH` | value | `1` child, `2` grandchild, and so on. |
| `JAD_PARENT_RUN_DIR` | path | Folder holding the caller's `messages.jsonl`: the parent subagent's run folder, or the profile's storage folder. |

The manifest always carries the subagent run ID and name, so concurrent runs stay
distinguishable even when `JAD_SUBAGENT_RUN_DIR` is unreadable.

### Model (the model that answered the response containing this exec call)

| Variable | Kind | Value |
|---|---|---|
| `JAD_MODEL_FILE` | path | Model file that answered, a fallback model when one did (D3). |
| `JAD_MODEL_BASE_FILE` | path | Base file of an own model; unset when there is none. |
| `JAD_MODEL_RESOLVED_FILE` | snapshot | Merged model in force: provider, real model name, API, base URL, request settings, efforts, hosted tools; `api_key_env` name only. |
| `JAD_REASONING_EFFORT` | value | Effort in force (for example `high`); unset when none. It comes from the alias suffix, not the file. |
| `JAD_MODEL_CONFIGURED_FILE` | path | The run's primary model file; set only when a fallback answered. |

### Tools

| Variable | Kind | Value |
|---|---|---|
| `JAD_TOOLSET_FILES` | path_list | Toolset files in force, priority order (first wins a clash). |
| `JAD_TOOLS_FILE` | snapshot | Exact tool definitions sent to the model this round (name, description, input schema) plus per tool its kind (`native`, `mcp`, `definition`, `hosted`), source file or `builtin`, and `"lazy": true` for tools loadable through `load_tool`. |
| `JAD_TOOL_DEFINITION_FILES` | path_list | Tool definition files, global then workspace. |

### Prompt

| Variable | Kind | Value |
|---|---|---|
| `JAD_PROMPT_FILES` | path_list | Prompt documents then project instruction files, in join order. Inline `instructions` text has no file and is in the manifest. |
| `JAD_SYSTEM_PROMPT_FILE` | snapshot | Exact prompt text sent this round. |

### Run state (no file) and the jad executable

| Variable | Kind | Value |
|---|---|---|
| `JAD_AGENT_KIND` | value | `profile`, or `subagent` when the call runs inside a subagent. A delegated profile run is `profile`. |
| `JAD_PLAN_MODE` | value | `1` when the owning run is in plan mode, else `0`; captured before exec's `read_only` normalization. |
| `JAD_EXECUTABLE` | path | The running `jad` binary (symlinks resolved), for helpers that call `jad` subcommands. Unset when the launch wiring does not know it or when it is not readable under the sandbox. Under restricted read paths, exec adds this one file to the sandbox's read paths unless a hidden path or fixed rule covers it. |

### Existing exec variables (unchanged, not part of the registry)

`JAD_RESULT` (shared result file of the whole exec call), `JAD_FUNCTIONS_DIR`, `JAD_RUNNER_DIR`.
Providers may not declare these names.

### Never exported

Names, keys and aliases (session, profile, agent name, subagent ID, model alias, toolset IDs)
live only in the manifest and snapshots. API key values, model key variable values, server
tokens, credential-bearing URLs, and `G/auth` content are never exported anywhere.

## Files

Snapshots are written into the exec call's private scratch directory next to the manifest:
`context.json`, `settings.json`, `subagent.json`, `model.json`, `tools.json`,
`system_prompt.txt`. They are deleted with the scratch directory and written before user code
starts. A listing call (no `code`) writes nothing.

Manifest (`context.json`): JSON object with `version`, `kind`, `plan_mode`, optional `errors`,
`variables` (every registered variable: name, kind, description, `set`), and one section per
provider (`workspace`, `session`, `profile`, `subagent`, `model`, `tools`, `prompt`, `run`).
A section that does not apply is omitted (`subagent` in a profile run). Each path entry is
`{"path": "...", "readable": bool}`. Additive manifest changes are allowed; ignore unknown keys.

Failure handling:

- Each file is written under a temporary name and renamed into place; no reader sees a
  truncated file.
- If a snapshot cannot be written, its variable is unset and the manifest records
  `{"file": "tools", "error": "..."}` in `errors`; the other files are still provided.
- If the manifest cannot be written, only `JAD_CONTEXT_FILE` is unset.
- A provider that returns an error or panics contributes nothing; its section records the
  error; the others continue. A name outside a provider's spec is dropped and logged.
- Every failure is logged once as a server warning. The exec call proceeds.

Redaction (manifest and snapshots only; source files are exposed as they are, D6): values of
`env` maps and `headers` are replaced by `"<redacted>"` (keys stay), `env_file` keeps its path,
`api_key_env` names stay, resolved key values never appear, URL userinfo is stripped and
sensitive query values are masked. One
shared function in `redact.go`; its tests pin the rules.

## Merge precedence (§8.2)

For a launch, in `internal/tools/native`:

1. The configured, allowlisted child environment is built as before (credential filtering is
   unchanged).
2. Every name of the contract is removed from it, **including names that end up unset**: the
   registry's reserved names (`Result.Reserved`) are cleared so an inherited, `env`, or
   `env_file` value can never stand in for a generated one.
3. Generated values are installed once. Generated values **win** over inherited, `env`, and
   `env_file` values, and `env_deny` does not apply to them (they are runtime variables, like
   `JAD_RESULT`).

Other `JAD_*` names are neither reserved nor scrubbed.

## messages.jsonl visibility (D7)

While `exec` runs, `JAD_MESSAGES_FILE` contains all earlier rounds and the current model
response, including the exec call itself. It does **not** contain the result of this call or of
any other call of the same batch, because outputs are appended after the whole batch. With
several exec calls in one response a helper cannot tell which is its own. Readers must treat the
file as read-only, ignore unknown (JAD-local) fields, and not cache byte offsets across reads.

## Standby interpreters

A standby's variables point at fixed names in its own scratch directory; manifest and snapshot
contents are written at handover, before user code, so they never enter the standby key.
Variables that vary by run (run dir, model file on fallback, plan mode) are part of the
launch environment and so of the key; pools partition by them. If a handover write fails, the
standby is discarded and the call runs fresh, which unsets what it cannot provide. For a
write call under an enforcing sandbox the read-only (plan-mode) form is prewarmed with its own
readability.

## Limitations

- **L1:** a run path without run information (for example `mcpSampler`) gets fewer variables
  (principle 7); everything that needs run info is unset there.
- **L3:** a `read.paths` root that is itself a symlink fails closed: the paths under it are
  treated as unreadable and unset.
- **L6:** if the context changes between a standby's spawn and its handover, the standby is
  discarded and the call runs fresh.

## Adding a variable

1. Add a `VarSpec` (name matching `^JAD_[A-Z0-9_]+$`, kind, one-line description) to an
   existing provider's `Spec()` and emit it in its `Build` through the `Builder` (`Path`,
   `PathList`, `Value`, `Snapshot`, `Manifest`). Or add a provider file and list it in
   `Providers` (explicit list, no `init()` registration).
2. Add a row to the matching table in this README (name, kind, value). The registry test fails
   until the README and the registry agree.
3. Add a provider test next to `providers_a_test.go` / `providers_b_test.go`.
4. Keep `JAD_ENV_VERSION` for an additive change; bump it when renaming, removing, or changing
   the meaning of a variable.

Names must be unique across providers and must not collide with `JAD_ENV_VERSION`,
`JAD_CONTEXT_FILE`, `JAD_RESULT`, `JAD_FUNCTIONS_DIR`, or `JAD_RUNNER_DIR`
(`ValidateRegistry`, tested in `registry_test.go`). Nothing in exec launch, standby, merge,
manifest, or failure code changes.

The provider API is internal Go only (D9): there are no user-configured variables and no HTTP
or tool endpoint for the manifest.
