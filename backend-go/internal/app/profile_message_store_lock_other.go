//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package app

import (
	"os"
	"path/filepath"
)

// lockQueueFile does not lock on this platform: the queue's records are still written by
// rename, so a reader never sees half a record, but two processes changing one queue folder
// at once are not ordered.
func lockQueueFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	return func() {}, nil
}
