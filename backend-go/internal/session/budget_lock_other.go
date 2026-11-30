//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd

package session

// lockBudgetFile does not lock on this platform: the ledger's process lock still orders the
// runs of one process, but two processes counting into one ledger may lose a count.
func lockBudgetFile(string) (func(), error) {
	return func() {}, nil
}
