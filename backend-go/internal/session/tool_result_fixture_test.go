package session

import "jad/backend-go/internal/tools"

// okResult is the result of a test tool that succeeded with body as its text. The catalog
// renders it as the empty v2 head line followed by body.
func okResult(body string) tools.Result {
	return tools.Result{Body: body, Meta: tools.ToolMeta{OK: true, Status: tools.StatusOK}}
}
