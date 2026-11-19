package native

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"jad/backend-go/internal/imagestore"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// readImageFile reads one image by path under a path policy, or from the image store when
// the path is a stored-image reference. It returns a ready tool result on failure. A
// non-empty label prefixes each message, so a call with several images names the part.
func readImageFile(path string, policy sessionfs.NativePathPolicy, store *imagestore.Store, maxBytes int64, execution tools.ExecutionContext, label string) ([]byte, tools.Result, bool) {
	policy = workspacePolicy(policy, execution)
	prefix := ""
	if label != "" {
		prefix = label + ": "
	}
	if name, isReference := strings.CutPrefix(path, imagestore.RefPrefix); isReference {
		data, _, err := store.OpenWithin(name, maxBytes)
		var tooLarge *imagestore.TooLargeError
		if errors.As(err, &tooLarge) {
			msg := fmt.Sprintf("%sthe image is %d bytes; the limit is %d", prefix, tooLarge.Size, maxBytes)
			res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "image_too_large", msg)
			res.Msg = msg
			return nil, res, false
		}
		if err != nil {
			msg := prefix + "the stored image cannot be read: " + oneLine(err.Error())
			res := tools.ExecutionErrorResult("", tools.StatusNotFound, "image_not_found", msg)
			res.Msg = msg
			return nil, res, false
		}
		return data, tools.Result{}, true
	}
	target, failure, ok := resolveExistingTargetResult(path, execution.WorkspaceRoot, policy)
	if !ok {
		return nil, failure, false
	}
	info, err := os.Lstat(target.openPath)
	if err != nil {
		return nil, imageReadFailureResult(err, target.errorPath, path), false
	}
	if !info.Mode().IsRegular() {
		res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "not_a_file", prefix+target.errorPath+" is not a regular file")
		res.Head = []tools.Information{{Key: "path", Value: path}}
		if label != "" {
			res.Msg = label
		}
		return nil, res, false
	}
	if info.Size() > maxBytes {
		res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "image_too_large", fmt.Sprintf("%s%s is larger than %d bytes", prefix, target.errorPath, maxBytes))
		res.Msg = fmt.Sprintf("%simage is larger than %d bytes", prefix, maxBytes)
		return nil, res, false
	}
	// The same open and identity check as read: the file read is the one Lstat described.
	data, _, err := readVerifiedTarget(target, info, maxBytes)
	if err != nil {
		if strings.Contains(err.Error(), "past configured limit") {
			res := tools.ExecutionErrorResult("", tools.StatusInvalidInput, "image_too_large", fmt.Sprintf("%s%s is larger than %d bytes", prefix, target.errorPath, maxBytes))
			res.Msg = fmt.Sprintf("%simage is larger than %d bytes", prefix, maxBytes)
			return nil, res, false
		}
		return nil, imageReadFailureResult(err, target.errorPath, path), false
	}
	return data, tools.Result{}, true
}

func imageReadFailureResult(err error, errorPath, requestedPath string) tools.Result {
	if errors.Is(err, fs.ErrNotExist) {
		res := tools.ExecutionErrorResult("", tools.StatusNotFound, "not_found", "Could not find "+errorPath, tools.Information{Key: "path", Value: errorPath})
		res.Head = []tools.Information{{Key: "path", Value: requestedPath}}
		return res
	}
	res := tools.ExecutionErrorResult("", tools.StatusError, "image_read_failed", "Could not read "+errorPath, tools.Information{Key: "path", Value: errorPath})
	res.Head = []tools.Information{{Key: "path", Value: requestedPath}}
	return res
}
