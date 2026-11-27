package native

import (
	"context"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// fakeProfileActions records what reached the port, so a refusal can be shown to stop before it.
type fakeProfileActions struct {
	tokens  *int64
	calls   []string
	failErr error
	// infoErr is what ProfileInfo answers (failErr is not used for it).
	infoErr error
}

func (f *fakeProfileActions) ProfileInfo(_ context.Context, _, session, profile string) (*int64, error) {
	f.calls = append(f.calls, "info "+session+" "+profile)
	return f.tokens, f.infoErr
}

func (f *fakeProfileActions) CompactProfile(_ context.Context, _, session, profile string) error {
	f.calls = append(f.calls, "compact "+session+" "+profile)
	return f.failErr
}

func (f *fakeProfileActions) ResetProfile(_ context.Context, _, session, profile string) error {
	f.calls = append(f.calls, "reset "+session+" "+profile)
	return f.failErr
}

func (f *fakeProfileActions) ProfileConfig(_ context.Context, ownerKey string, _ sessionfs.ProfileRun) (sessionfs.ProfileConfig, error) {
	f.calls = append(f.calls, "config "+strings.ReplaceAll(ownerKey, "\x00", " "))
	return sessionfs.ProfileConfig{Profile: "own"}, f.failErr
}
