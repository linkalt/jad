# Native `task` Tool Design

**Status:** Implemented

## Goal

`task` is a persistent, session-owned task plan for an agent. It records small operational tasks with optional extra JSON (`data_ext`). It is an agent-only tool: description, parameters and results are compact and written for the model.

## Minimal calls

```ts
task({})                              // alias of list: open tasks, newest updated first
task({title: "Plan task storage"})  // add as todo
task({title: "Implement now", status: "in-progress"})
task({id: "T-001"})                 // get
task({id: "T-001", status: "blocked"})
task({action: "done", id: "T-001"})
task({action: "delete", id: "T-001"})
task({filter: ["storage&T-0*"], limit: 10})   // one element: both terms; two elements would be OR
task({items: [                       // several actions, one call, all or nothing
  {title: "Write tests"}, {id: "T-001", status: "done"}, {action: "delete", id: "T-002"}
]})
```

Parameters: `action`, `id`, `title`, `status`, `priority`, `tags`, `data_ext`, `filter`, `limit`, `cursor`, `items`. The former `detail`, `documents`, `tag`, `q` and `ops` are removed (T-080); `documents` links in a stored legacy `tasks.json` are preserved on disk but not exposed.

Creation permits only `todo` (the default) and `in-progress`. Existing tasks may transition to `blocked` or `done`.

## Metadata

Each task stores an opaque, monotonic ID, title, status, priority, tags, `data_ext`, and creation and update times.

`data_ext` is a JSON object. Numbers keep their exact text, values are deep-copied, and size and nesting are bounded by `max_data_ext_bytes` and `max_data_ext_depth`. On update, omission preserves it, a new object replaces it and `{}` clears it.

## Lifecycle and normalization

`action` is optional when intent is unambiguous: a title creates, an ID gets, an ID plus editable fields updates, and no target lists. Compatible aliases normalize before validation (`create`, `complete`, `remove`, `taskId`, `maxItems`, and spacing/case variants).

The canonical actions are `list`, `get`, `add`, `update`, `done`, and `delete`. Delete requires explicit action and an exact ID. Completion is idempotent.

Ids may be written `1`, `T-1`, `t1` or `T-001`; all mean `T-001`. Anything that is not a positive integer after that is `invalid_task_id`.

## List

`task({})` returns active work (`todo`, `in-progress`, `blocked`). Use `status` for one state or `status: "all"` for every task. Lists can also filter by `priority` and by `filter`: an array of shared filter expressions (T-089, `filter_expr.go`) tested against the id, title, tags, or `data_ext` keys and values. Elements combine with OR (so `["storage", "T-0*"]` is now OR, an intentional change from the earlier AND); inside one element an unescaped `&` ANDs terms and a leading `!` negates a term (a negated term holds when no candidate matches); precedence is `!` > `&` > OR, `\` escapes `*?&!\`. A term with `*` or `?` is a case-insensitive glob over the whole text; any other term is a case-insensitive substring. A blank element is refused. The count and total bytes of patterns are bounded by `max_filter_patterns` and `max_filter_bytes`.

Order is newest `updated_at` first, ties broken by the higher numeric ID. Each line shows id, status, priority, title, `#tags`, `updated:<time>` and, when present, the compact `data_ext`. `get` shows the same update time. The page is cut by `limit` and by `max_list_bytes`; when matches remain the result carries `next`, the arguments for the following call including a `cursor` (the first line is always shown, so paging always moves forward).

## Batch

`items` holds 1 to `max_batch_ops` (default 20, hard max 200) objects with the same fields as a flat call. It cannot be combined with another top-level field (`invalid_batch`), and a longer list is `batch_too_large`. Each item is normalized and validated like a flat call, then all run in order against one loaded document and are written once. The batch is all or nothing: the first item that breaks a rule, names a task that does not exist or hits a store limit stops it before the write. The result is `batch_failed` with `failed_op` (1-based), `op_error_code`, `op_error`, `task_id`/`open_ids` for a missing task, and `applied: 0`. The `ops` spelling is still accepted as an alias of `items`.

A successful batch answers one line per item (mutation lines omit the title and tags and are never cut). List sections share `max_list_bytes`; a later section that gets no line ends its header with `, over budget, ask again alone` and prints no cursor. Items cannot refer to ids created earlier in the same batch.

`task_not_found` carries `open_ids`: the ids of tasks that are not done, in list order, at most `list_limit`, then `(+N more)`. A miss, or `done` on a task that is already done, writes nothing.

## Persistence and safety

State is stored as `tasks.json` inside `tools.native.task.storage_dir` (default `.tasks` beneath the selected profile's `paths.profiles.<name>.tool_storage` root, or `setting.cwd` when no profile is selected; a configured relative directory resolves from the session cwd; absolute directories are used as configured) as an atomic JSON document (the temporary file is synced before the rename), guarded by a process-local mutex and a cross-process lock file `.tasks.json.jad-lock` beside it (`sessionlock`), held from the load to the write, so separate processes sharing a storage directory do not lose updates. The lock file is persistent. Reading while `tasks.json` does not exist yet takes no lock and creates nothing (no directory, no lock file). IDs are never reused after deletion. A malformed task file is never overwritten: reads and mutations return an operational storage error.

`tools.native.task` configures `storage_dir`, capacity, and output limits: task count, list count/bytes, batch size (`max_batch_ops`), title length, tag counts and lengths, `data_ext` size/depth, filter pattern count/bytes, and storage bytes. The former `max_documents` and `max_document_chars` are removed and refused at load. A configured relative storage directory resolves from the session cwd; only the default sits under the selected profile's `tool_storage` root; absolute directories are accepted as explicit harness configuration and bypass the profile root. These settings remain backend policy rather than routine model arguments.

The definition is opt-in through `sample/tools/native/task.json` and must exactly match the in-code schema. The schema has no top-level `allOf`; `Execute` enforces the per-action rules (`missing_title`, `missing_task_id`, `missing_update`, and the rest) for flat calls and for every op of a batch. Definition files with earlier schemas (`taskInputSchemaV1`, the pre-P3 and the pre-T-080 schema) are still accepted and the current schema is served.

Decision record: `backend-go/DECISIONS.md`, "Native `task` redesign"; proposal: `task-redesign.md`.
