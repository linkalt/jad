package native

import (
	"errors"
	"fmt"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// taskBatchOverBudget ends the header of a list section that matched tasks but could
// not show one of them because earlier sections spent the shared max_list_bytes. The
// text is fixed: it is the only marker of that case, and no next_offset follows it.
const taskBatchOverBudget = ", over budget, ask again alone"

// taskBatchLimit is the most ops one call may hold. Settings built by hand without
// the limit get the default.
func taskBatchLimit(settings sessionfs.NativeTaskSettings) int {
	if settings.MaxBatchOps < 1 {
		return int(sessionfs.DefaultNativeTaskMaxBatchOps)
	}
	return int(settings.MaxBatchOps)
}

// executeTaskBatch runs the ops of one call in order against one load of the store and
// writes once. It is all or nothing: the first op that breaks a rule or names a task
// that does not exist stops the batch before anything is written.
func executeTaskBatch(arguments map[string]any, execution tools.ExecutionContext, settings sessionfs.NativeTaskSettings, store *TaskStore) (tools.Result, error) {
	limit := taskBatchLimit(settings)
	// items is the batch; ops is its old name, read only from a call that was not normalized
	// (I5 folds ops into items).
	key := "items"
	if _, has := arguments[key]; !has {
		key = "ops"
	}
	items, isList := arguments[key].([]any)
	if !taskNoExtra(arguments, key) || !isList || len(items) == 0 {
		return taskBatchRefusal(execution.CallID, "invalid_batch", fmt.Sprintf("ops must be a list of 1 to %d task objects and cannot be combined with other fields", limit)), nil
	}
	if len(items) > limit {
		return taskBatchRefusal(execution.CallID, "batch_too_large", fmt.Sprintf("A batch holds at most %d ops", limit)), nil
	}
	calls := make([]taskCall, len(items))
	ops := make([]TaskOp, len(items))
	for index, item := range items {
		fields, isObject := item.(map[string]any)
		if !isObject {
			return taskBatchRefusal(execution.CallID, "invalid_batch", fmt.Sprintf("ops must be a list of 1 to %d task objects and cannot be combined with other fields", limit)), nil
		}
		call, failure := parseTaskCall(fields, settings)
		if failure != nil {
			return taskBatchFailure(execution.CallID, index, tools.StatusInvalidInput, failure.code, failure.summary, nil), nil
		}
		calls[index], ops[index] = call, call.op
	}
	outcome, err := store.Apply(ops, settings)
	if err != nil {
		if outcome.Failed < 0 {
			// The store could not be read or written; no op is to blame.
			return taskStorageError(execution.CallID, err), nil
		}
		code, summary := "task_operation_failed", err.Error()
		var storageError *TaskStoreError
		if errors.As(err, &storageError) {
			code = "task_storage_error"
		}
		return taskBatchFailure(execution.CallID, outcome.Failed, tools.StatusError, code, summary, nil), nil
	}
	if outcome.Miss != nil {
		id := ops[outcome.Failed].ID
		extra := []tools.Information{{Key: "task_id", Value: id}}
		if openIDs := taskOpenIDs(outcome.Miss); openIDs != "" {
			extra = append(extra, tools.Information{Key: "open_ids", Value: openIDs})
		}
		return taskBatchFailure(execution.CallID, outcome.Failed, tools.StatusNotFound, "task_not_found", "No task has that id", outcome.Miss, extra...), nil
	}

	// List sections share max_list_bytes; the line of an op that changed a task is
	// never cut, because the model needs every id and every outcome. The first list line
	// of the call is shown even when it alone is over the budget, so a list that is the
	// only one of its call always moves next_offset past at least one task. A later section that
	// gets no line says "over budget" and prints no next_offset.
	v1Remaining := settings.MaxListBytes
	v1ListShown := false
	v1Lines := make([]string, 0, len(ops))

	v2Remaining := settings.MaxListBytes
	v2ListShown := false
	v2Lines := make([]string, 0, len(ops))
	var addedIDs []string

	for index, result := range outcome.Results {
		call := calls[index]
		number := index + 1
		task := result.Task
		switch call.op.Action {
		case taskActionAdd:
			addedIDs = append(addedIDs, task.ID)
			v1Lines = append(v1Lines, fmt.Sprintf("%d %s %s | %s | %s", number, call.op.Action, task.ID, task.Status, task.Priority))
		case taskActionUpdate:
			v1Lines = append(v1Lines, fmt.Sprintf("%d %s %s | %s | %s", number, call.op.Action, task.ID, task.Status, task.Priority))
		case taskActionDone, taskActionDelete:
			v1Lines = append(v1Lines, fmt.Sprintf("%d %s %s", number, call.op.Action, task.ID))
		case taskActionGet:
			v1Lines = append(v1Lines, fmt.Sprintf("%d get %s", number, taskListLine(task, false)))
			compactJSON, err := marshalTaskGetV2(task)
			if err != nil {
				return taskRenderFailed(execution.CallID), nil
			}
			v2Lines = append(v2Lines, fmt.Sprintf("%d get %s", number, compactJSON))
		case taskActionList:
			v1Shown := make([]string, 0, len(result.List.Tasks))
			for _, listed := range result.List.Tasks {
				line := "  " + taskListLine(listed, call.detail)
				size := int64(len(line) + 1)
				if size > v1Remaining && v1ListShown {
					break
				}
				v1Remaining = max(v1Remaining-size, 0)
				v1ListShown = true
				v1Shown = append(v1Shown, line)
			}
			v1Header := fmt.Sprintf("%d list %d of %d", number, len(v1Shown), result.List.Total)
			if next := call.op.Filter.Offset + len(v1Shown); next < result.List.Total {
				if len(v1Shown) == 0 {
					// The shared budget was spent: next_offset would equal this
					// section's offset, a pointer that does not move. Say so instead.
					v1Header += taskBatchOverBudget
				} else {
					v1Header += fmt.Sprintf(", next_offset %d", next)
				}
			}
			v1Lines = append(v1Lines, v1Header)
			v1Lines = append(v1Lines, v1Shown...)

			v2Shown := make([]string, 0, len(result.List.Tasks))
			for _, listed := range result.List.Tasks {
				line := "  " + taskListLineV2(listed, call.detail)
				size := int64(len(line) + 1)
				if size > v2Remaining && v2ListShown {
					break
				}
				v2Remaining = max(v2Remaining-size, 0)
				v2ListShown = true
				v2Shown = append(v2Shown, line)
			}
			v2Header := fmt.Sprintf("%d list %d of %d", number, len(v2Shown), result.List.Total)
			if next := call.op.Filter.Offset + len(v2Shown); next < result.List.Total {
				if len(v2Shown) == 0 {
					v2Header += taskBatchOverBudget
				} else {
					v2Header += fmt.Sprintf(", cursor %s", encodeTaskOffsetCursor(next))
				}
			}
			v2Lines = append(v2Lines, v2Header)
			v2Lines = append(v2Lines, v2Shown...)
		}
	}
	verb := "run"
	if outcome.Wrote {
		verb = "applied"
	}
	var head []tools.Information
	if outcome.Wrote {
		head = append(head, tools.Information{Key: "applied", Value: len(ops)})
		if len(addedIDs) > 0 {
			head = append(head, tools.Information{Key: "ids", Value: addedIDs})
		}
	}
	return tools.Result{
		Head: head,
		Body: strings.Join(v2Lines, "\n"),
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
		V1: &tools.ResultOptions{
			ID:          execution.CallID,
			Status:      tools.StatusOK,
			Summary:     fmt.Sprintf("%d ops %s", len(ops), verb),
			Information: []tools.Information{{Key: "action", Value: "batch"}, {Key: "count", Value: len(ops)}},
			Content:     &tools.Content{Encoding: "utf8", Text: strings.Join(v1Lines, "\n")},
		},
	}, nil
}

// taskBatchRefusal is the result of a batch refused before any op ran.
func taskBatchRefusal(callID, code, summary string) tools.Result {
	res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, code, summary, tools.Information{Key: "applied", Value: 0})
	res.Msg = summary
	return res
}

// taskBatchFailure is the result of a batch stopped by op index (0-based here, 1-based in
// the result). Nothing was written.
func taskBatchFailure(callID string, index int, status tools.Status, code, message string, miss *TaskMiss, extra ...tools.Information) tools.Result {
	information := []tools.Information{
		{Key: "failed_op", Value: index + 1},
		{Key: "op_error_code", Value: code},
		{Key: "op_error", Value: message},
	}
	information = append(information, extra...)
	information = append(information, tools.Information{Key: "applied", Value: 0})
	entries := append([]tools.Information{{Key: "error_type", Value: "execution"}, {Key: "error_code", Value: "batch_failed"}}, information...)
	var fix any
	if miss != nil && len(miss.OpenIDs) > 0 {
		fix = map[string]any{"one_of": miss.OpenIDs}
	}
	return tools.Result{
		Error: "batch_failed",
		Msg:   message,
		Fix:   fix,
		Head: []tools.Information{
			{Key: "op", Value: index + 1},
			{Key: "op_code", Value: code},
		},
		Meta: tools.ToolMeta{V: 1, OK: false, Code: "batch_failed", Status: status},
		V1: &tools.ResultOptions{
			ID:          callID,
			Status:      status,
			Summary:     fmt.Sprintf("Op %d failed: nothing was applied", index+1),
			Information: entries,
		},
	}
}
