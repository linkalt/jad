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
		return codeContextOKResult(nil, "")
	}
	var v2Out strings.Builder
	if total > len(files) {
		fmt.Fprintf(&v2Out, "(%d of %d tasks shown)\n", len(files), total)
	}
	for _, file := range files {
		document, err := store.load(file.task)
		if err != nil {
			fmt.Fprintf(&v2Out, "%s: error: %s\n", file.task, oneLine(err.Error()))
			continue
		}
		fmt.Fprintf(&v2Out, "%s: %d entries, generation %d", file.task, len(document.Entries), document.Generation)
		if document.LastUpdatedBy != "" {
			v2Out.WriteString(", by " + document.LastUpdatedBy)
		}
		fmt.Fprintf(&v2Out, ", %s\n", file.modified.UTC().Format(time.RFC3339))
		if document.Description != "" {
			v2Out.WriteString(indentCodeContext(document.Description, "  ") + "\n")
		}
	}
	return codeContextOKResult(nil, v2Out.String())
}
