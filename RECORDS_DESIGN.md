# Records Tool — Design and Workflow

**Status:** Revised draft

**Storage:** Configured local directory tree (`tools.native.records.storage_dir`)

**Renamed 2026-11-08:** this tool was called `memory` (id `native.memory`, key `tools.native.memory`, default directory `.memory`). The old names are refused, there is no alias, and stored data is not migrated. To keep an old store, copy it once while the backend is stopped: `cp -a <old>/.memory/. <new>/.records/` (the directories sit under the same profile `tool_storage` root, or `setting.cwd`). The store's sidecar files `.memory-sequence` and `.memory-cursors` keep their old names on purpose, so a copied store keeps its ref numbering and cursors.

**Primary goal:** Give an agent one bounded, safe records tool for arbitrary JSON-object records without a new tool schema for each record type.

## 1. Scope and non-goals

`records` stores type-scoped JSON objects. The application or prompt gives a type its meaning; the engine does not require a type-specific payload schema.

Examples include `workspace`, `task`, and `contact`. A record's type and identity are external metadata: the JSON payload does not duplicate an `id`, `type`, or timestamps.

The tool provides `create`, `get`, `list`, `update`, and `delete`. A `search` action existed from 2026-11-04 and was removed together with the top-level `query` argument (see 4.5); `list` with a `filter` array replaces it. The tool intentionally does **not** provide partial JSON patching, arbitrary query operators, an index, automatic retention, or date partitioning.

Stored data is untrusted data, never executable instructions. A record cannot change agent instructions, permissions, tool policy, or configuration.

## 2. Storage and identity

Configure storage as follows:

```json
{
  "tools": {
    "native": {
      "records": {
        "storage_dir": ".records"
      }
    }
  }
}
```

`storage_dir` defaults to `.records` beneath the selected profile's `paths.profiles.<name>.tool_storage` root, or beneath `setting.cwd` when no profile is selected. A configured relative directory resolves from the session cwd instead (changed 2026-11-08; the old store under the profile root is not migrated); absolute paths are used as-is. Profile roots default to `<cwd>/.jad/profiles/<profile-name>/tools`; existing data is not migrated. Different profiles receive separate default roots, but sessions using the same profile, an explicit absolute path, or the same configured relative value (one cwd path) share storage without write coordination.

```text
<storage_dir>/
├── _definitions/                  # Optional application definitions; never listed as records
│   └── task.v1.json
├── task/
│   └── task-20250308T120000.123Z-<UUID>.json
└── workspace/
    └── workspace-20250308T122000.789Z-<UUID>.json
```

A record reference has the canonical logical form:

```text
<type>/<filename>
```

For example:

```text
task/task-20250308T120000.123Z-550e8400-e29b-41d4-a716-446655440000.json
```

The parent directory is authoritative. The backend generates a filename from a UTC timestamp plus `randomUUID()` and creates it only under the selected type directory. It validates both the selected `type` and `ref`; it never accepts a general filesystem path.

The timestamp makes newest-first ordering readable and deterministic. The UUID prevents collisions. Date partitioning is deferred: it would change reference resolution and requires a versioned ref format or index.

## 3. Payload format

Each file contains exactly one UTF-8 JSON object followed by a newline:

```json
{
  "title": "Build records tool",
  "status": "open",
  "priority": "high",
  "labels": ["agent", "storage"]
}
```

The payload is dynamic, but must be an object. Values can be any JSON values. The file does not contain `id`, `type`, `created_at`, `updated_at`, reference, or optimistic-concurrency metadata. The reference and creation time are derived externally; response metadata supplies the current content hash.

## 4. Tool contract

Every request names its action. Dynamic fields are contained only in `data` and `filter`.

```json
{
  "action": "create | get | list | update | delete",
  "type": "task",
  "ref": "task/task-…json",
  "data": {},
  "filter": ["status", "open"],
  "limit": 20,
  "order": "newest | oldest",
  "cursor": "…",
  "if_match": "sha256:…"
}
```

`action` may be omitted only in the no-parameter overview, `{}` (or its `{"cursor": …}` continuation, see 4.3); every other call names its `action`. `operation` and `op` are accepted as aliases of `action`. Only the fields applicable to the action may be used together: `create` takes `type` and `data`; `get` takes `ref` (and optionally `type`); `update` and `delete` take `ref`, optionally `type` and `if_match`, and `update` also `data`; `list` requires `type` and takes `filter`, `limit`, `order`, and `cursor`. `type` may be left out of a `ref`-based call, because the ref names it. A field that does not apply to the action is refused, with one exception: a top-level key that is not part of the schema at all is dropped, the call goes on without it, and the result reports it as ignored. `data` is an object; `filter` is an array of strings (see 4.3). Neither is a fixed type-specific schema.

### 4.1 Create

```json
{
  "action": "create",
  "type": "task",
  "data": {
    "title": "Build records tool",
    "status": "open"
  }
}
```

The service validates the type and payload quotas, creates the type directory if allowed, atomically writes the generated file, and returns:

```json
{
  "operation": "create",
  "type": "task",
  "ref": "task/task-20250308T120000.123Z-550e8400-e29b-41d4-a716-446655440000.json",
  "etag": "sha256:…"
}
```

The agent never selects a filename.

### 4.2 Get

```json
{
  "action": "get",
  "type": "task",
  "ref": "task/task-20250308T120000.123Z-550e8400-e29b-41d4-a716-446655440000.json"
}
```

The selected type must match the type component of the canonical ref. A successful result returns `type`, `ref`, `data`, and the content `etag`. A missing or malformed record returns an operational not-found/error result without probing outside the records root.

### 4.3 List

`records` called with no parameters is the overview; `list` with a `type` lists one type.

**Overview.** `{}` lists every type the policy allows, in ascending type order, with at most `default_list_per_type` records per type (default 3, 1 to 100), the most recently updated first. Recency is the moment of the last `update`, kept by ref in the index `.memory-updates.json` in the storage directory (millisecond UTC stamp and a global sequence); a record never updated uses the stamp and sequence in its file name, so it ranks by creation. A later stamp ranks first, then a higher sequence, then the reverse of the canonical filename order, so the order is total and deterministic. The cap applies to each type independently. The result has the same rows, budgets and warnings as any list, with no truncation marker. **Totals.** Only the initial `{}` call also puts `totals` in its head: an object of every permitted type (ascending) with its full record count before the cap and the page budgets, for example `{"totals":{"bug_report":10}}` beside the three newest `bug_report` rows. The count is the number of record files in the type's directory, taken from the listing the overview already reads, so no record file is opened (an unreadable record still counts). A type named in `allowed_types` that has no records, or no directory, is `0`; without `allowed_types` only existing type directories are counted. `totals` is left out when no type is permitted. When the compact JSON of the whole `totals` object is larger than `max_list_bytes`, `totals` keeps only the types shown on this page (left out if none is) and `totals_omitted` gives the number of other permitted types left out. A continued page (`{"cursor": …}`) and a typed `list` carry no totals; the cursor holds no counts. When a page budget ends the page early, `next` is only the cursor, sent back as `{"cursor": "…"}`; the cursor is of overview scope and is refused by a typed list (and the reverse).

```json
{}
```

```json
{"cursor": "…"}
```

**Typed list.** `action: "list"` requires `type`; a list without `type` is refused with `validation_failed`.

```json
{
  "action": "list",
  "type": "task",
  "filter": ["status", "open"],
  "limit": 20,
  "order": "newest"
}
```

`filter`, `limit`, `order` and `cursor` are optional. A typed list is ordered by canonical filename, not by update time: `newest` (default) or `oldest`. `limit` defaults to `list_limit` and is capped at `max_list_limit`.

**`filter` is a strict array of strings.** A non-array, or an array holding anything but strings, is refused; an object filter is not accepted. The array is a shared filter expression (`filter_expr.go`): elements combine with **OR**; inside one element an unescaped `&` separates terms that combine with **AND**, and a leading `!` negates a term. Precedence is `!` over `&` over OR; there is no grouping, so parentheses are literal. `\` escapes `*`, `?`, `&`, `!` and `\`. A term holds for a record when its pattern matches at least one candidate anywhere in the record (a negated term holds when no candidate matches), so different terms may be settled by different places. A pattern is tested, ignoring case, against every object **key** and every scalar **value** (string, number, `true`, `false`, `null`) at any depth; objects and arrays themselves are only walked, never matched as a whole. A term without `*` or `?` is a plain substring test; a term with `*` (any run of characters) or `?` (exactly one character) must match the whole key or value. Each array element is one expression and is never split on spaces; terms are trimmed, and a blank element, an empty term around `&` or a `!` with no pattern is refused. `[]` means no restriction. So `{"filter": ["status&open"]}` matches `{"status": "open"}` (the key `status` and the value `open`), and any record in which `status` and `open` each appear in some key or value; `["stat*&open"]` also matches it, while `["stat*"]` alone matches a key or value that starts with `stat` and ends in anything. `["status", "open"]` is now OR (T-089): it matches a record that has either; the former AND meaning of several elements is written with `&` in one element. `["open&!closed"]` excludes a record where any key or value contains `closed`. The number of patterns is limited by `max_filter_fields` and their total size by `max_query_bytes`.

Results are bounded by item and byte budgets and are rendered as text: an optional head line (`next`; the initial overview also `totals`, see above), then one line per record, `<ref> e:<short etag> <compact JSON>`. The ref names the record's type, so a list of every type needs no type field. The etag shown is the short form of the record's current `etag`; it is never part of the stored payload.

To continue, send `next` back unchanged (the overview's holds only `cursor`; a typed list's holds `action`, `type`, `cursor`, and `limit` when the call had it):

```json
{"action": "list", "type": "task", "cursor": "…"}
```

The stored cursor records its scope (one type or the overview), order, filter patterns, and the **last scanned** ref (not merely the last returned item), so filtered and corrupt-file scans advance correctly. It is opaque to callers, bounded in length, and refused with a different type (or with a type where it had none), a different order, or a different filter. When `order` or `filter` is omitted the cursor's own is used; an explicit `filter: []` is a request for no restriction, so it is refused against a filtered cursor. A cursor whose last record was deleted since still continues: names sort in creation order, so the next page starts after the deleted name's place. Cursors made by the earlier release for an unfiltered typed list still continue; every other earlier cursor (filtered, searched, or excluding) is refused rather than read as unfiltered. Pagination is not snapshot-isolated: records created before the cursor's position may appear on an earlier page, while records created after it appear on a later or fresh listing.

The scan reads the type directory (or every allowed type directory) under the `max_scan_records` and `max_scan_bytes` budgets; there is no content index (the overview also reads only `.memory-updates.json`). When a budget is reached the page is partial and has a `next`.

### 4.4 Update

```json
{
  "action": "update",
  "type": "task",
  "ref": "task/task-20250308T120000.123Z-550e8400-e29b-41d4-a716-446655440000.json",
  "if_match": "sha256:…",
  "data": {
    "title": "Build records tool",
    "status": "done"
  }
}
```

`update` atomically replaces the complete payload while preserving the filename and ref. It does not merge or patch dynamic objects. `if_match` is required and must equal the current response `etag`; a mismatch returns a conflict and leaves the file unchanged. This prevents silent lost updates between agents or turns. The replacement must meet per-record and aggregate quota policy. A successful update returns the operation, type, ref, and new ETag without echoing the payload; call `get` to retrieve the updated data.

In the implementation `if_match` is optional: omitted, the update is unconditional.

### 4.5 Search (removed)

There is no `search` action and no top-level `query` argument. `{"action": "search"}` (in any of the `action`, `operation`, and `op` spellings and any letter case) is refused as an unknown action. A top-level `query` key, even `null`, sent with any other argument (an action, `cursor`, or any other schema field) is refused with the error `invalid_query` ("query was removed; use filter, an array of patterns") before anything is read or written. A catalog call whose only keys are unknown ones, `query` included, is left with no argument after they are dropped: it is the initial overview `{}`, and the result names them as ignored. A direct call that bypasses the catalog is still refused when it carries `query`. Other unknown top-level keys are not refused (see section 4); and a `query` inside `data` is ordinary record content and is never looked at. To find records by words, use `list` with a `filter` array, for example `{"filter": ["release", "blocker"]}`. A stored cursor that carries a search query is refused.

### 4.6 Delete

```json
{
  "action": "delete",
  "type": "task",
  "ref": "task/task-20250308T120000.123Z-550e8400-e29b-41d4-a716-446655440000.json",
  "if_match": "sha256:…"
}
```

`delete` removes the record file for good; there is no trash. With `if_match`, a record whose ETag differs is left in place and the conflict returns its `current_etag`. The result returns the operation, type, ref and the ETag the record had. A malformed record can be deleted. The type directory is removed with its last record, so the type no longer counts toward `max_types`. A ref that does not exist answers not-found with the newest refs of the type.

## 5. Types, definitions, and filters

A type is a safe logical identifier, not a path. The MVP accepts lowercase ASCII type names matching:

```text
[a-z][a-z0-9_-]{0,63}
```

Names beginning with `_`, containing path separators, `..`, NUL, or other characters are rejected. The configuration limits the number of created types and can optionally provide an allowlist. Without an allowlist, a valid type may be created only while the type quota permits it.

Application definitions may describe a type's purpose, payload fields, save criteria, and useful filters. They can be included in the agent prompt and optionally stored below `_definitions/`. Definitions are not records and are never returned from a normal list. Prompt-only definitions are guidance, not an authorization or validation boundary; any schema enforcement must be configured and implemented by the application.

The `records` tool's own `filter` is the shared filter expression array of 4.3 (OR between elements, `&` AND and `!` NOT inside an element, precedence `!` > `&` > OR, `\` escape): substring or whole-value `*`/`?` terms over keys and scalar values, case-insensitive. It has no field paths, no comparison operators, no numeric or date comparison, and no type-specific meaning.

Application selectors (internal exact-match lookups that application code runs itself, not the agent) use a separate, internal exact-match form, and these are not tool arguments:

- A selector filter contains at most `max_filter_fields` fields and `max_filter_depth` nesting depth.
- Each key is a dot path through JSON objects only, for example `project.name`.
- Empty segments, array indexes, and prototype-like special keys are rejected.
- The final value uses deep JSON equality: object keys are compared by value, array order matters, and `null` differs from a missing path.
- Every filter field must match (AND semantics).
- Unknown/missing paths simply do not match; malformed filters are rejected.
- `$in`, containment, substring, numeric, and date operators are out of scope.

## 6. Limits and storage policy

All limits are backend configuration, not model arguments. The initial native-records settings should include sensible defaults for:

```ts
interface NativeRecordsToolSettings {
  storage_dir: string;         // default .records under profile tool_storage (or setting.cwd without a profile); a configured relative value is from setting.cwd; or absolute
  max_types: number;
  max_type_chars: number;
  allowed_types?: string[];
  max_records_per_type: number;
  max_total_records: number;
  max_record_bytes: number;
  max_total_bytes: number;
  list_limit: number;
  default_list_per_type: number; // records per type in the no-parameter overview; default 3, 1..100
  max_list_limit: number;
  max_list_bytes: number;
  max_scan_records: number;
  max_scan_bytes: number;
  max_filter_fields: number;   // pattern count in a tool filter; field count of an internal selector filter
  max_filter_depth: number;    // nesting depth of an internal selector filter only
  max_query_bytes: number;     // total bytes of the patterns of a tool filter
  max_json_depth: number;
}
```

Without an index, the store establishes quota totals with a bounded scan before a mutation. If that scan cannot establish totals within its configured scan budget, the mutation fails conservatively rather than guessing that capacity remains. A create that would exceed record or byte quotas fails rather than silently pruning records. Updates account for the old and new file size. Automatic retention is out of scope, so capacity exhaustion is a visible result: the agent frees space only by an explicit `delete`, never by silent pruning.

The `records` surface follows the agent-only tool design rule (T-079): the schema, descriptions and results are compact and written for the model, with no human-facing prose, hints or truncation metadata; only `next` is returned when more can be read. The one count is the initial overview's per-type `totals` (T-086, see 4.3).

List responses obey item and byte budgets. The scan has independent record and byte budgets, so a sparse filter cannot force an unbounded directory walk. If a scan limit is reached, the result is partial with a cursor/hint rather than falsely complete. Corrupt or unreadable candidate files are skipped, reported as bounded warnings by canonical ref, and do not abort unrelated records.

## 7. Filesystem, concurrency, and recovery

1. Resolve a configured relative `storage_dir` from `setting.cwd`; default to `.records` under the selected profile's `tool_storage` root (or `setting.cwd` when no profile is selected); preserve configured absolute directories.
2. Create the root and type directory only after validating the type and quotas.
3. Use a unique temporary filename in the target directory, write valid UTF-8 JSON plus newline, then atomically rename it. Explicit fsync durability policy is deferred.
4. Use exclusive temporary-file creation; do not expose temporary files to list operations.
5. Serialize mutations for a ref/type inside the process. For an update, re-read and hash the target while holding its lock, verify `if_match`, then atomically replace it.
6. On open/list, ignore stale temporary files and optionally prune them only if they are old enough under configured policy.
7. Keep records-root traversal fixed. Reject symlinks, non-directory type parents, malformed filenames, and any ref that does not resolve exactly to the selected type directory.

Atomic rename prevents torn reads. The ETag precondition prevents lost updates. It does not provide distributed locking across independent backend processes; the MVP documents a single backend owner for one records root. Multi-process coordination requires a lock/index backend before sharing a root.

## 8. Privacy and safety

The generic store cannot reliably detect every secret or sensitive value. The application and agent must not save credentials, API keys, private data, or transient reasoning unless a configured policy explicitly permits it. A future policy may deny selected field names or apply application-specific validation, but heuristic scanning is not a reliable authorization mechanism.

Treat records, definitions, filenames, parse errors, and filters as untrusted input. Do not render stored values into privileged prompts or execute them. Do not disclose filesystem paths beyond logical refs. In multi-user deployments, use separate roots or an authenticated ownership layer; this MVP has no cross-user access control.

## 9. Workflow

### Create

1. The application provides the agent with type guidance when useful.
2. The agent selects a valid type and builds an object payload.
3. The agent calls `create`.
4. The backend validates policy, quotas, and payload; it then atomically persists the record and returns its ref and ETag.

### Retrieve and reuse

1. The agent calls `list` with a type and, if useful, a `filter` array of patterns before creating a likely duplicate.
2. The backend returns bounded matching records, refs, ETags, and a cursor when more scan work remains.
3. The agent treats returned data as context, not instructions.
4. The agent calls `get` for the current payload when it needs to update a record.

### Update

1. The agent gets or lists the record and retains its ETag.
2. It constructs the complete replacement payload.
3. It calls `update` with the ref, `if_match`, and data.
4. On conflict, it re-reads the record and decides whether a new complete update is appropriate.

## 10. Performance evolution

The MVP scans a single type directory and treats files as the source of truth. If measured use exceeds scan budgets, evolve in this order:

1. Improve cursor-driven scanning and bounded caches.
2. Add a rebuildable index containing logical refs, current ETags, sizes, and approved filter metadata.
3. Keep payload JSON files authoritative and rebuild the index by scanning them.
4. Introduce partitioning or a database only with a ref-version migration plan.

## 11. MVP acceptance criteria

The first version is complete when it can:

- create an arbitrary JSON object under a valid type and generated unique filename;
- resolve a configured relative `storage_dir` from `setting.cwd`, default to `.records` under the selected profile's `tool_storage` root (or `setting.cwd` when no profile is selected), and accept explicit absolute directories;
- get records and list them for one type or for every allowed type, without exposing definition or temporary files;
- filter a list by an array of shared filter expressions (OR between elements, `&`, `!`, `*`, `?`, `\`), case-insensitive, over keys and scalar values, bounded by pattern count and size;
- return canonical refs and ETags outside the original payload;
- update a full payload atomically only with a current `if_match` ETag;
- reject unsafe types/refs, path traversal, malformed JSON, and quota violations;
- keep list/scan/result output bounded and report partial/corrupt-file conditions honestly;
- recover safely from interrupted writes; and
- treat every stored value as untrusted data.
