package sessionfs

import (
	"fmt"
	"path/filepath"
	"strings"
)

// FunctionsDirCWD starts a functions_dir that is relative to the working directory instead of
// the workspace folder W: "{cwd}/<path>", for a library that belongs to the project the
// session works in.
const FunctionsDirCWD = "{cwd}"

// SplitFunctionsDir is where the function library of exec or tool_smith lies, as configured:
// base and the path below it, rel. A plain relative functions_dir is relative to the
// workspace folder W (the .jad/exec and .jad/functions of the workspace, which the sandbox
// keeps sealed for everything but the tool that owns them); without a W it is relative to the
// working directory. "{cwd}/<path>" is relative to the working directory whatever W is. The
// result is not resolved: the caller resolves links and checks where it ends. An empty,
// absolute or ".." value, a "{cwd}" without a path after it and a base that is not known are
// errors.
func SplitFunctionsDir(configured, workspaceDir, cwd string) (base, rel string, err error) {
	if strings.TrimSpace(configured) == "" {
		return "", "", fmt.Errorf("functions_dir is empty")
	}
	if filepath.IsAbs(configured) || strings.HasPrefix(configured, "/") {
		return "", "", fmt.Errorf("functions_dir %q must be relative to the workspace", configured)
	}
	for _, part := range strings.Split(filepath.ToSlash(configured), "/") {
		if part == ".." {
			return "", "", fmt.Errorf("functions_dir %q must not contain ..", configured)
		}
	}
	base, rel = workspaceDir, configured
	if base == "" {
		base = cwd
	}
	if rest, found := strings.CutPrefix(filepath.ToSlash(configured), FunctionsDirCWD); found {
		if rest != "" && !strings.HasPrefix(rest, "/") {
			return "", "", fmt.Errorf("functions_dir %q: %s may only be followed by a / and a path", configured, FunctionsDirCWD)
		}
		if rel = strings.TrimLeft(rest, "/"); filepath.Clean(rel) == "." {
			return "", "", fmt.Errorf("functions_dir %q needs a path after %s", configured, FunctionsDirCWD)
		}
		base = cwd
	}
	if base == "" {
		return "", "", fmt.Errorf("the workspace root is unknown")
	}
	return base, rel, nil
}
