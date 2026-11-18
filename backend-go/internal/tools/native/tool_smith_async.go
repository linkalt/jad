package native

import (
	"context"
	"regexp"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/tools"
)

const asyncKindToolSmith asyncmgr.Kind = "tool_smith"

var toolSmithRunID = regexp.MustCompile(`^smith_[0-9a-f]{8}$`)

var toolSmithAsync = shellAsyncSpec{
	kind: asyncKindToolSmith, idPrefix: "smith_", idPattern: toolSmithRunID,
	noun: "Script", labelPrefix: "script: ", resultsDir: "tool_smith",
}

// startToolSmithAsync runs the script as a handle of the async manager and blocks up to
// blockMs for it.
func startToolSmithAsync(ctx context.Context, host *AsyncHost, script toolSmithScript, blockMs *int64) (string, error) {
	execution := script.execution
	// The interaction hooks are dropped on purpose: the call has already returned, so a
	// question raised by a nested tool now has no one to answer it and no call to render it
	// into. The sync path keeps them because its call is still open (P6BM-25: required, not
	// a divergence to fix).
	execution.RequestInteraction = nil
	execution.OnInteractionResolved = nil
	script.execution = execution
	res, err := startShellAsync(ctx, host, toolSmithAsync, shellStopBound(script.settings.Child), execution, shellLabel(toolSmithAsync, script.body), blockMs, func(runCtx context.Context) shellRunResult {
		return runToolSmithScript(runCtx, script)
	})
	if err != nil {
		return "", err
	}
	text, renderErr := tools.Render(tools.ResultFormatV1, execution.CallID, res)
	if renderErr != nil {
		return "", nil
	}
	return text, nil
}
