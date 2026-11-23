package native

import (
	"context"
	"strconv"
	"strings"

	"jad/backend-go/internal/sessionfs"
)

// fakeProfileActions records what reached the port, so a refusal can be shown to stop before it.
type fakeProfileActions struct {
	tokens    *int64
	calls     []string
	documents []sessionfs.ProfileDocumentChange
	models    []sessionfs.ProfileDocumentChange
	toolsets  []sessionfs.ProfileDocumentChange
	failErr   error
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

func (f *fakeProfileActions) EditProfile(_ context.Context, ownerKey string, request sessionfs.ProfileEditRequest) (sessionfs.ProfileEditResult, error) {
	f.calls = append(f.calls, request.Action+" "+strings.ReplaceAll(ownerKey, "\x00", " ")+" "+request.IfMatch+" "+request.HistoryID+" "+string(request.Contents))
	f.documents = append(f.documents, request.Documents...)
	f.models = append(f.models, request.Models...)
	f.toolsets = append(f.toolsets, request.Toolsets...)
	return sessionfs.ProfileEditResult{Profile: "own", Action: request.Action}, f.failErr
}

func (f *fakeProfileActions) ProfileHistory(_ context.Context, ownerKey string, limit int, before string) (sessionfs.ProfileHistory, error) {
	f.calls = append(f.calls, "history "+strings.ReplaceAll(ownerKey, "\x00", " ")+" "+strconv.Itoa(limit)+before)
	return sessionfs.ProfileHistory{Profile: "own"}, f.failErr
}
