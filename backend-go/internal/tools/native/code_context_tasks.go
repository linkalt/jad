package native

import (
	"fmt"
	"strings"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// codeContextTasks answers a call without a task: the tasks of the storage, most recently
// written first, with their descriptions and entry counts. It reads only the task files,
// never the code, so it says nothing of staleness; list with task does.
func codeContextTasks(store codeContextStore, settings sessionfs.NativeCodeContextSettings, execution tools.ExecutionContext) tools.Result {
	files, total, err := store.tasks(settings.MaxScanTasks)
	if err != nil {
		return codeContextStoreFailure(execution.CallID, err)
	}
	if total == 0 {
		return codeContextOKResult(
			execution.ResultFormat,
			"code_context: no tasks yet; read a range with a task to start one\n",
			nil,
			"",
		)
	}
	var v1Out strings.Builder
	var v2Out strings.Builder
	if total > len(files) {
		fmt.Fprintf(&v1Out, "code_context: the %d most recently written of %d tasks (max_scan_tasks); list one with task\n", len(files), total)
		fmt.Fprintf(&v2Out, "(%d of %d tasks shown)\n", len(files), total)
	} else {
		fmt.Fprintf(&v1Out, "code_context: %d tasks, most recently written first; list one with task\n", total)
	}
	var entriesBuf strings.Builder
	for _, file := range files {
		document, err := store.load(file.task)
		if err != nil {
			fmt.Fprintf(&entriesBuf, "%s: error: %s\n", file.task, oneLine(err.Error()))
			continue
		}
		fmt.Fprintf(&entriesBuf, "%s: %d entries, generation %d", file.task, len(document.Entries), document.Generation)
		if document.LastUpdatedBy != "" {
			entriesBuf.WriteString(", by " + document.LastUpdatedBy)
		}
		fmt.Fprintf(&entriesBuf, ", %s\n", file.modified.UTC().Format(time.RFC3339))
		if document.Description != "" {
			entriesBuf.WriteString(indentCodeContext(document.Description, "  ") + "\n")
		}
	}
	entries := entriesBuf.String()
	v1Out.WriteString(entries)
	v2Out.WriteString(entries)
	return codeContextOKResult(execution.ResultFormat, v1Out.String(), nil, v2Out.String())
}

// codeContextTaskDescriptionLine is the task's description as get and list head their
// answer with, starting with a newline; empty when the task has none.
func codeContextTaskDescriptionLine(document codeContextDocument) string {
	if document.Description == "" {
		return ""
	}
	return "\ntask description: " + strings.ReplaceAll(document.Description, "\n", "\n  ")
}
