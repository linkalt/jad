//go:build linux

package native

import (
	"os"
	"path/filepath"
	"testing"
)

// A bind source is refused when a link lies anywhere on its way or it leaves its root; a
// folder and a regular file both open.
func TestOpenBindSourceRefusesLinks(t *testing.T) {
	root := resolvedTempDir(t)
	writeWorkspaceFile(t, filepath.Join(root, "dir", "inner", "file"), "x")
	if err := os.Symlink(filepath.Join(root, "dir"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path string
		dir  bool
		ok   bool
	}{
		{filepath.Join(root, "dir"), true, true},
		{filepath.Join(root, "dir", "inner", "file"), false, true},
		{filepath.Join(root, "dir", "inner", "file"), true, false},
		{filepath.Join(root, "link"), true, false},
		{filepath.Join(root, "link"), false, false},
		{filepath.Join(root, "link", "inner"), true, false},
		{filepath.Join(root, "missing"), false, false},
	} {
		file, err := openBindSource(test.path, test.dir)
		if (err == nil) != test.ok {
			t.Errorf("openBindSource(%s, %v) = %v", test.path, test.dir, err)
		}
		if file != nil {
			file.Close()
		}
		checked, err := openBindSourceChecked(test.path, openBindFlags(test.dir))
		if (err == nil) != test.ok {
			t.Errorf("openBindSourceChecked(%s, %v) = %v", test.path, test.dir, err)
		}
		if checked != nil {
			checked.Close()
		}
	}
	for _, test := range []struct {
		root, path string
		ok         bool
	}{
		{root, filepath.Join(root, "dir", "inner"), true},
		{filepath.Join(root, "dir"), filepath.Join(root, "dir", "inner"), true},
		{root, filepath.Join(root, "link", "inner"), false},
		{filepath.Join(root, "link"), filepath.Join(root, "link", "inner"), false},
		{filepath.Join(root, "dir"), root, false},
		{filepath.Join(root, "dir"), filepath.Join(root, "link"), false},
	} {
		file, err := openBindSourceBelow(test.root, test.path)
		if (err == nil) != test.ok {
			t.Errorf("openBindSourceBelow(%s, %s) = %v", test.root, test.path, err)
		}
		if file != nil {
			file.Close()
		}
	}
}
