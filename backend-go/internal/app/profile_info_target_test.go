package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// profileInfoTarget binds an inspection to exactly the profile the address names, resolved from
// the caller's own workspace and session: the caller's own profile (Own) by every form that names
// it, another profile by its own settings, and the same session and profile strings in another
// workspace are not the caller's.
func TestProfileInfoTargetBindsTheNamedProfile(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	profileFile := func(workspace, profile string) string {
		return filepath.Join(workspace, ".jad", "profiles", filepath.FromSlash(profile)+".json")
	}
	type want struct {
		workspace, session, profile, file string
		own                               bool
	}
	cases := []struct {
		owner, address string
		want           want
	}{
		{ownerA, "", want{"a", "s1", "dev/base", profileFile(w.a, "dev/base"), true}},
		{ownerA, "dev/base", want{"a", "s1", "dev/base", profileFile(w.a, "dev/base"), true}},
		{ownerA, "s1/dev/base", want{"a", "s1", "dev/base", profileFile(w.a, "dev/base"), true}},
		{ownerA, "a/s1/dev/base", want{"a", "s1", "dev/base", profileFile(w.a, "dev/base"), true}},
		{ownerA, "local:a/s1/dev/base", want{"a", "s1", "dev/base", profileFile(w.a, "dev/base"), true}},
		// A bare caller key is resolved to its workspace before anything is compared.
		{"only-b\x00dev/base", "", want{"b", "only-b", "dev/base", profileFile(w.b, "dev/base"), true}},
		{"only-b\x00dev/base", "local:b/only-b/dev/base", want{"b", "only-b", "dev/base", profileFile(w.b, "dev/base"), true}},
		{"only-b\x00dev/base", "s1/dev/base", want{"b", "s1", "dev/base", profileFile(w.b, "dev/base"), false}},
		// The same session and profile in another workspace is another profile.
		{ownerA, "local:b/s1/dev/base", want{"b", "s1", "dev/base", profileFile(w.b, "dev/base"), false}},
		{ownerA, "b/s1/review/reviewer", want{"b", "s1", "review/reviewer", profileFile(w.b, "review/reviewer"), false}},
		// A peer of the same session.
		{accessPeer, "review/reviewer", want{"b", "s1", "review/reviewer", profileFile(w.b, "review/reviewer"), false}},
		{accessPeer, "local:b/s1/dev/base", want{"b", "s1", "dev/base", profileFile(w.b, "dev/base"), true}},
	}
	for _, c := range cases {
		target, err := m.profileInfoTarget(c.owner, c.address)
		if err != nil {
			t.Errorf("%q from %q: %v", c.address, c.owner, err)
			continue
		}
		got := want{target.Location.Root.ID, target.Location.SessionID, target.Config.Profile, target.Config.ProfilePath, target.Own}
		if got != c.want {
			t.Errorf("%q from %q:\n got %+v\nwant %+v", c.address, c.owner, got, c.want)
		}
		if _, err := os.Stat(target.Config.MessagesPath); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q from %q: the transcript %s exists after the binding (%v)", c.address, c.owner, target.Config.MessagesPath, err)
		}
		if _, err := os.Stat(target.Config.ProfileStateDir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q from %q: the profile state %s exists after the binding (%v)", c.address, c.owner, target.Config.ProfileStateDir, err)
		}
	}
}

// profileInfoTarget fails closed: no caller, an address that is not a local profile, a profile
// that does not exist, one whose access refuses the caller and a workspace that is not listed are
// refused, never answered with the caller's own profile.
func TestProfileInfoTargetRefusesWhatItCannotBind(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"none"`)})
	m := w.messenger()
	for _, owner := range []string{"", "a:s1", "\x00dev/base", "a:s1\x00", remoteTranscriptCaller, "s1\x00dev/base", "c:s1\x00dev/base", "a:s1\x00base", "a:s1\x00dev/base/x"} {
		if _, err := m.profileInfoTarget(owner, ""); !errors.Is(err, errProfileInfoNoCaller) {
			t.Errorf("owner %q: %v, want no caller", owner, err)
		}
	}
	// A named target that the caller would reach does not make a key usable whose session does
	// not exist or whose profile is no <category>/<name>: it is no caller, and the target is not
	// looked up.
	for _, owner := range []string{"a:s1\x00base", "a:s1\x00dev/base/x", "a:s1\x00s1/dev/base", "a:s1\x00a/s1/dev/base", "a:s1\x00local:dev/base", "a:ghost\x00dev/base", "b:ghost\x00dev/base"} {
		for _, address := range []string{"dev/base", "s1/dev/base", "local:b/s1/dev/base", "b/s1/review/reviewer"} {
			if _, err := m.profileInfoTarget(owner, address); !errors.Is(err, errProfileInfoNoCaller) {
				t.Errorf("owner %q, address %q: %v, want no caller", owner, address, err)
			}
		}
	}
	for _, address := range []string{"local:a/s1", "local:a", "remote:peer/s1/dev/base", "self", "dev", "dev/base/x/y/z", "a:s1/dev/base", "profile:dev/base", " dev/base", "local:a/s1/dev"} {
		if _, err := m.profileInfoTarget(ownerA, address); !errors.Is(err, sessionfs.ErrInvalidMessageRef) {
			t.Errorf("address %q: %v, want an invalid address", address, err)
		}
	}
	for _, address := range []string{"review/reviewer", "s1/dev/ghost", "nope/dev/base", "c/s1/dev/base"} {
		if target, err := m.profileInfoTarget(ownerA, address); err == nil {
			t.Errorf("address %q is bound to %+v", address, target)
		} else if _, denied := deniedBy(err); denied {
			t.Errorf("address %q: %v, want an unknown target, not a refusal", address, err)
		}
	}
	if _, err := m.profileInfoTarget(ownerA, "review/reviewer"); !errors.Is(err, native.ErrProfileUnknown) {
		t.Errorf("a profile the session does not have: %v, want unknown", err)
	}
	if _, err := m.profileInfoTarget(accessNeighbour, "s1/review/reviewer"); err == nil {
		t.Error("a profile whose access refuses the caller is bound")
	} else if by, denied := deniedBy(err); !denied || by != "profile" {
		t.Errorf("a refusing profile: %v, want denied by profile", err)
	}
	// The refused profile itself is still its own target.
	if target, err := m.profileInfoTarget("b:s1\x00review/reviewer", ""); err != nil || !target.Own || target.Config.Profile != "review/reviewer" {
		t.Errorf("the refusing profile's own binding: %+v, %v", target, err)
	}

	unlisted := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	if target, err := unlisted.messenger().profileInfoTarget(ownerA, "local:b/s1/dev/base"); err == nil {
		t.Errorf("a workspace that is not listed is bound: %+v", target)
	}
}

// With one root, the caller's key is a bare session: its workspace is still the root's, so every
// form of the caller's own profile is bound to it.
func TestProfileInfoTargetBindsABareCallerOfOneRoot(t *testing.T) {
	loaded, fixture := layoutConfig(t, catalogSpec(), map[string]string{})
	resolver, err := NewResolver(loaded.Roots, map[string]string{}, CatalogConfig{SnapshotTurns: 24, MaxPageTurns: 50})
	if err != nil {
		t.Fatal(err)
	}
	m := profileMessenger{resolver: resolver}
	workspace := loaded.Roots[0].ID
	for _, address := range []string{"", "dev/coder", "session-1/dev/coder", workspace + "/session-1/dev/coder", "local:" + workspace + "/session-1/dev/coder"} {
		target, err := m.profileInfoTarget("session-1\x00dev/coder", address)
		if err != nil {
			t.Errorf("%q: %v", address, err)
			continue
		}
		if !target.Own || target.Location.Root.ID != workspace || target.Location.SessionID != "session-1" || target.Config.Profile != "dev/coder" || target.Config.ProfileStateDir != profileState(fixture) {
			t.Errorf("%q: bound to %+v (own %v)", address, target.Location, target.Own)
		}
	}
	// A bare or qualified key of one root resolves without its session being looked at: a
	// session that does not exist is still no caller, whatever it names.
	for _, owner := range []string{"ghost\x00dev/coder", workspace + ":ghost\x00dev/coder", "session-1\x00coder", workspace + ":session-1\x00session-1/dev/coder"} {
		for _, address := range []string{"", "dev/coder", "session-1/dev/coder", "local:" + workspace + "/session-1/dev/coder"} {
			if _, err := m.profileInfoTarget(owner, address); !errors.Is(err, errProfileInfoNoCaller) {
				t.Errorf("owner %q, address %q: %v, want no caller", owner, address, err)
			}
		}
	}
	// The remote API's reader is no local caller, even where its key resolves as a bare session.
	if _, err := m.profileInfoTarget(remoteTranscriptCaller, "session-1/dev/coder"); !errors.Is(err, errProfileInfoNoCaller) {
		t.Errorf("the remote reader: %v, want no caller", err)
	}
}

// A load error of another profile's own toolset is shortened, so it tells nothing of that
// profile's files; the profile itself keeps the full error.
func TestProfileInfoTargetShortensAnotherProfilesLoadError(t *testing.T) {
	service, _ := ownToolsetWorkspace(t, t.TempDir(), &recordingProvider{}, `{}`, `{"based_on":"global:coding/full","set":{"native":{"async":{"max_handles":9}}}}`)
	m := profileMessenger{resolver: service.resolver}
	short := "profile dev/coder: one of its own toolsets could not be loaded"
	if _, err := m.profileInfoTarget("s1\x00dev/other", "dev/coder"); err == nil || err.Error() != short {
		t.Errorf("another profile's toolset error: %v, want %q", err, short)
	}
	if _, err := m.profileInfoTarget("s1\x00dev/coder", ""); err == nil || !strings.Contains(err.Error(), "lean.json") {
		t.Errorf("the own profile's toolset error: %v, want the full error", err)
	}
}

// CheckProfileCaller admits exactly the callers profileInfoTarget binds for: a top-level run of an
// existing session's <category>/<name>. A child and every key that names no caller are refused by
// class, with nothing of a target looked up.
func TestCheckProfileCallerAdmitsOnlyALocalTopLevelCaller(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	ctx := context.Background()
	for _, owner := range []string{ownerA, "b:s1\x00dev/base"} {
		if err := m.CheckProfileCaller(ctx, tools.ExecutionContext{SessionKey: owner}); err != nil {
			t.Errorf("caller %q: %v", owner, err)
		}
	}
	for _, depth := range []int{1, -1} {
		err := m.CheckProfileCaller(ctx, tools.ExecutionContext{SessionKey: ownerA, AgentDepth: depth})
		if class, reason, ok := inspectionClass(err); !ok || class != native.ProfileInspectionChildDenied || reason != "" {
			t.Errorf("depth %d: %v, want child denied", depth, err)
		}
	}
	for _, owner := range []string{"", "a:s1", "\x00dev/base", "a:s1\x00", remoteTranscriptCaller, "s1\x00dev/base", "c:s1\x00dev/base", "a:s1\x00base", "a:s1\x00dev/base/x", "a:s1\x00s1/dev/base", "a:s1\x00local:dev/base", "a:ghost\x00dev/base", "b:ghost\x00dev/base"} {
		err := m.CheckProfileCaller(ctx, tools.ExecutionContext{SessionKey: owner})
		if class, reason, ok := inspectionClass(err); !ok || class != native.ProfileInspectionNoCaller || reason != "" {
			t.Errorf("owner %q: %v, want no caller", owner, err)
		}
	}
}
