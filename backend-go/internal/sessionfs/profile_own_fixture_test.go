package sessionfs

import (
	"path/filepath"
	"testing"
)

// ownFixture is a workspace whose profile dev/coder has a file the tests write and own files
// below its own folder.
type ownFixture struct {
	f        wsFixture
	w        string
	location Location
	file     string
}

// ownFixtureBase is the start of a dev/coder profile file that runs the shared openai/default.
const ownFixtureBase = `{"models":["openai/default"],"model_default":"openai/default"`

// newOwnFixture is a workspace proj whose dev/coder profile file is ownFixtureBase alone.
func newOwnFixture(t *testing.T) ownFixture {
	t.Helper()
	f := newWSFixture(t)
	w := f.workspace(t, "proj", `{}`)
	file := filepath.Join(w, ".jad", "profiles", "dev", "coder.json")
	wsPut(t, file, ownFixtureBase+`}`)
	return ownFixture{f: f, w: w, location: f.reload(t, w), file: file}
}

func (f wsFixture) reload(t *testing.T, w string) Location {
	t.Helper()
	config := wsMustLoad(t, f, w)
	location, err := Resolve(config.Roots, "s1")
	if err != nil {
		t.Fatal(err)
	}
	return location
}

// ownModel is the file of dev/coder's own model id.
func (e ownFixture) ownModel(id string) string {
	return filepath.Join(e.w, ".jad", "profile-own", "dev", "coder", "models", filepath.FromSlash(id)+".json")
}
