package execenv

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/tools"
)

type fakeFileInfo struct {
	fs.FileInfo
}

func fakeStatFor(existing ...string) func(string) (os.FileInfo, error) {
	set := make(map[string]struct{}, len(existing))
	for _, p := range existing {
		set[p] = struct{}{}
	}
	return func(path string) (os.FileInfo, error) {
		if _, ok := set[path]; ok {
			return fakeFileInfo{}, nil
		}
		return nil, os.ErrNotExist
	}
}

func captureLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	return logger, &buf
}

func TestCoreVariablesAndEmptyRegistry(t *testing.T) {
	res := BuildWithOptions(Source{}, Options{Providers: []Provider{}})

	if got := res.Reserved(); !slices.Equal(got, []string{ContextFileName, EnvVersionName}) {
		t.Fatalf("Reserved() = %v", got)
	}

	env := res.Env("/tmp/scratch-1")
	if env[EnvVersionName] != EnvVersion {
		t.Fatalf("%s = %q, want %q", EnvVersionName, env[EnvVersionName], EnvVersion)
	}
	wantCtx := filepath.Join("/tmp/scratch-1", ContextFileBasename)
	if env[ContextFileName] != wantCtx {
		t.Fatalf("%s = %q, want %q", ContextFileName, env[ContextFileName], wantCtx)
	}

	dir := t.TempDir()
	wr := res.Write(dir)
	if len(wr.Unset) != 0 || len(wr.Errors) != 0 {
		t.Fatalf("Write() unexpected failures: %+v", wr)
	}

	raw, err := os.ReadFile(filepath.Join(dir, ContextFileBasename))
	if err != nil {
		t.Fatalf("ReadFile(context.json): %v", err)
	}
	var manifest struct {
		Version   int            `json:"version"`
		Variables []VariableInfo `json:"variables"`
		Errors    []WriteError   `json:"errors"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("Unmarshal(context.json): %v", err)
	}
	if manifest.Version != EnvVersionNumber {
		t.Errorf("version = %d, want %d", manifest.Version, EnvVersionNumber)
	}
	if len(manifest.Errors) != 0 {
		t.Errorf("errors = %+v, want empty", manifest.Errors)
	}
	if len(manifest.Variables) != 2 {
		t.Fatalf("variables len = %d, want 2: %+v", len(manifest.Variables), manifest.Variables)
	}
	for _, v := range manifest.Variables {
		if !v.Set {
			t.Errorf("core variable %s should be marked set", v.Name)
		}
	}
}

func TestPathPathListAndValueEmitters(t *testing.T) {
	readable1 := filepath.Join(string(filepath.Separator), "readable", "one.json")
	readable2 := filepath.Join(string(filepath.Separator), "readable", "two.json")
	unreadable := filepath.Join(string(filepath.Separator), "secret", "hidden.json")
	missing := filepath.Join(string(filepath.Separator), "missing", "gone.json")
	relative := "relative/file.json"

	p := stubProvider{
		spec: ProviderSpec{
			Section: "paths",
			Variables: []VarSpec{
				{Name: "JAD_READABLE_PATH", Kind: VarPath, Description: "Readable path.", ManifestKey: "readable_path"},
				{Name: "JAD_UNREADABLE_PATH", Kind: VarPath, Description: "Unreadable path.", ManifestKey: "unreadable_path"},
				{Name: "JAD_MISSING_PATH", Kind: VarPath, Description: "Missing path.", ManifestKey: "missing_path"},
				{Name: "JAD_REL_PATH", Kind: VarPath, Description: "Relative path.", ManifestKey: "rel_path"},
				{Name: "JAD_MIXED_LIST", Kind: VarPathList, Description: "Mixed list.", ManifestKey: "mixed_list"},
				{Name: "JAD_ALL_UNREADABLE_LIST", Kind: VarPathList, Description: "All unreadable.", ManifestKey: "unreadable_list"},
				{Name: "JAD_SET_VALUE", Kind: VarValue, Description: "Set value."},
				{Name: "JAD_EMPTY_VALUE", Kind: VarValue, Description: "Empty value."},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Path("JAD_READABLE_PATH", readable1)
			out.Path("JAD_UNREADABLE_PATH", unreadable)
			out.Path("JAD_MISSING_PATH", missing)
			out.Path("JAD_REL_PATH", relative)
			out.PathList("JAD_MIXED_LIST", []string{readable1, missing, unreadable, relative, readable2})
			out.PathList("JAD_ALL_UNREADABLE_LIST", []string{unreadable, missing})
			out.Value("JAD_SET_VALUE", "high")
			out.Value("JAD_EMPTY_VALUE", "")
			return nil
		},
	}

	res := BuildWithOptions(Source{
		Readable: func(path string) bool {
			return path == readable1 || path == readable2
		},
	}, Options{
		Providers: []Provider{p},
		Stat:      fakeStatFor(readable1, readable2, unreadable),
	})

	env := res.Env("/tmp/scratch")
	if env["JAD_READABLE_PATH"] != readable1 {
		t.Errorf("JAD_READABLE_PATH = %q, want %q", env["JAD_READABLE_PATH"], readable1)
	}
	for _, unsetName := range []string{"JAD_UNREADABLE_PATH", "JAD_MISSING_PATH", "JAD_REL_PATH", "JAD_ALL_UNREADABLE_LIST", "JAD_EMPTY_VALUE"} {
		if _, exists := env[unsetName]; exists {
			t.Errorf("%s should be unset, got %q", unsetName, env[unsetName])
		}
	}
	wantList := readable1 + string(os.PathListSeparator) + readable2
	if env["JAD_MIXED_LIST"] != wantList {
		t.Errorf("JAD_MIXED_LIST = %q, want %q", env["JAD_MIXED_LIST"], wantList)
	}
	if env["JAD_SET_VALUE"] != "high" {
		t.Errorf("JAD_SET_VALUE = %q, want high", env["JAD_SET_VALUE"])
	}

	dir := t.TempDir()
	wr := res.Write(dir)
	if len(wr.Unset) != 0 || len(wr.Errors) != 0 {
		t.Fatalf("Write() failed: %+v", wr)
	}

	raw, err := os.ReadFile(filepath.Join(dir, ContextFileBasename))
	if err != nil {
		t.Fatalf("ReadFile(context.json): %v", err)
	}
	var doc struct {
		Paths struct {
			ReadablePath   *PathEntry  `json:"readable_path"`
			UnreadablePath *PathEntry  `json:"unreadable_path"`
			MissingPath    *PathEntry  `json:"missing_path"`
			RelPath        *PathEntry  `json:"rel_path"`
			MixedList      []PathEntry `json:"mixed_list"`
			UnreadableList []PathEntry `json:"unreadable_list"`
		} `json:"paths"`
		Variables []VariableInfo `json:"variables"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("Unmarshal(context.json): %v", err)
	}

	if doc.Paths.ReadablePath == nil || doc.Paths.ReadablePath.Path != readable1 || !doc.Paths.ReadablePath.Readable {
		t.Errorf("readable_path = %+v", doc.Paths.ReadablePath)
	}
	if doc.Paths.UnreadablePath == nil || doc.Paths.UnreadablePath.Path != unreadable || doc.Paths.UnreadablePath.Readable {
		t.Errorf("unreadable_path = %+v", doc.Paths.UnreadablePath)
	}
	if doc.Paths.MissingPath != nil || doc.Paths.RelPath != nil {
		t.Errorf("missing/relative paths should be omitted from manifest: missing=%+v rel=%+v", doc.Paths.MissingPath, doc.Paths.RelPath)
	}
	wantMixed := []PathEntry{
		{Path: readable1, Readable: true},
		{Path: unreadable, Readable: false},
		{Path: readable2, Readable: true},
	}
	if !slices.Equal(doc.Paths.MixedList, wantMixed) {
		t.Errorf("mixed_list = %+v, want %+v", doc.Paths.MixedList, wantMixed)
	}
	if !slices.Equal(doc.Paths.UnreadableList, []PathEntry{{Path: unreadable, Readable: false}}) {
		t.Errorf("unreadable_list = %+v", doc.Paths.UnreadableList)
	}

	// Nil Readable treats all paths conservatively as unreadable.
	resNilReadable := BuildWithOptions(Source{}, Options{
		Providers: []Provider{p},
		Stat:      fakeStatFor(readable1, readable2, unreadable),
	})
	if _, ok := resNilReadable.Env("/tmp/scratch")["JAD_READABLE_PATH"]; ok {
		t.Fatalf("expected nil Readable to leave path variable unset")
	}
}

func TestSpecEnforcementDropsOffSpecAndWrongKind(t *testing.T) {
	logger, logs := captureLogger()
	p := stubProvider{
		spec: ProviderSpec{
			Section: "spec_check",
			Variables: []VarSpec{
				{Name: "JAD_ALLOWED_VAL", Kind: VarValue, Description: "Allowed value."},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Value("JAD_ALLOWED_VAL", "ok")
			out.Value("JAD_OFF_SPEC", "nope")
			out.Path("JAD_ALLOWED_VAL", filepath.Join(string(filepath.Separator), "tmp", "x"))
			return nil
		},
	}

	res := BuildWithOptions(Source{}, Options{
		Providers: []Provider{p},
		Stat:      fakeStatFor(filepath.Join(string(filepath.Separator), "tmp", "x")),
		Logger:    logger,
	})
	env := res.Env("/tmp/scratch")
	if env["JAD_ALLOWED_VAL"] != "ok" {
		t.Fatalf("JAD_ALLOWED_VAL = %q, want ok", env["JAD_ALLOWED_VAL"])
	}
	if _, ok := env["JAD_OFF_SPEC"]; ok {
		t.Fatalf("off-spec JAD_OFF_SPEC should be dropped")
	}
	logOut := logs.String()
	if !strings.Contains(logOut, "JAD_OFF_SPEC") || !strings.Contains(logOut, "mismatched kind") {
		t.Fatalf("expected warnings for off-spec and mismatched kind, got: %s", logOut)
	}
}

func TestProviderIsolationDropsErrorAndPanicEntries(t *testing.T) {
	logger, logs := captureLogger()

	errProvider := stubProvider{
		spec: ProviderSpec{
			Section: "broken_err",
			Variables: []VarSpec{
				{Name: "JAD_ERR_VAL", Kind: VarValue, Description: "Err val."},
				{Name: "JAD_ERR_SNAP", Kind: VarSnapshot, Description: "Err snap."},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Value("JAD_ERR_VAL", "partial")
			out.Snapshot("JAD_ERR_SNAP", "err.json", func() ([]byte, error) {
				return []byte(`{}`), nil
			})
			out.Manifest("partial", "should-be-dropped")
			return errors.New("boom")
		},
	}

	panicProvider := stubProvider{
		spec: ProviderSpec{
			Section: "broken_panic",
			Variables: []VarSpec{
				{Name: "JAD_PANIC_VAL", Kind: VarValue, Description: "Panic val."},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Value("JAD_PANIC_VAL", "partial")
			out.Manifest("partial", "should-be-dropped")
			panic("kaboom")
		},
	}

	healthyProvider := stubProvider{
		spec: ProviderSpec{
			Section: "healthy",
			Variables: []VarSpec{
				{Name: "JAD_HEALTHY_VAL", Kind: VarValue, Description: "Healthy val."},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Value("JAD_HEALTHY_VAL", "alive")
			out.Manifest("status", "good")
			return nil
		},
	}

	emptyProvider := stubProvider{
		spec: ProviderSpec{
			Section:   "empty_section",
			Variables: []VarSpec{{Name: "JAD_UNUSED", Kind: VarValue, Description: "Unused."}},
		},
		build: func(src Source, out *Builder) error { return nil },
	}

	res := BuildWithOptions(Source{}, Options{
		Providers: []Provider{errProvider, panicProvider, healthyProvider, emptyProvider},
		Logger:    logger,
	})

	// Reserved still contains variables from failing providers.
	for _, name := range []string{"JAD_ERR_VAL", "JAD_ERR_SNAP", "JAD_PANIC_VAL", "JAD_HEALTHY_VAL"} {
		if !slices.Contains(res.Reserved(), name) {
			t.Fatalf("Reserved() missing %s", name)
		}
	}

	env := res.Env("/tmp/scratch")
	if _, ok := env["JAD_ERR_VAL"]; ok {
		t.Errorf("JAD_ERR_VAL from failing provider should be dropped")
	}
	if _, ok := env["JAD_ERR_SNAP"]; ok {
		t.Errorf("JAD_ERR_SNAP from failing provider should be dropped")
	}
	if _, ok := env["JAD_PANIC_VAL"]; ok {
		t.Errorf("JAD_PANIC_VAL from panicking provider should be dropped")
	}
	if env["JAD_HEALTHY_VAL"] != "alive" {
		t.Errorf("JAD_HEALTHY_VAL = %q, want alive", env["JAD_HEALTHY_VAL"])
	}

	dir := t.TempDir()
	wr := res.Write(dir)
	if len(wr.Unset) != 0 || len(wr.Errors) != 0 {
		t.Fatalf("Write() unexpected errors: %+v", wr)
	}
	if _, err := os.Stat(filepath.Join(dir, "err.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("snapshot from failing provider should not be written")
	}

	raw, err := os.ReadFile(filepath.Join(dir, ContextFileBasename))
	if err != nil {
		t.Fatalf("ReadFile(context.json): %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	errSec := doc["broken_err"].(map[string]any)
	if errSec["error"] != "boom" || errSec["partial"] != nil {
		t.Errorf("broken_err section = %+v", errSec)
	}
	panicSec := doc["broken_panic"].(map[string]any)
	if !strings.Contains(fmt.Sprint(panicSec["error"]), "kaboom") || panicSec["partial"] != nil {
		t.Errorf("broken_panic section = %+v", panicSec)
	}
	if doc["healthy"].(map[string]any)["status"] != "good" {
		t.Errorf("healthy section = %+v", doc["healthy"])
	}
	if _, exists := doc["empty_section"]; exists {
		t.Errorf("empty_section should be omitted when empty")
	}

	// Exactly one warning per failing provider.
	warnLines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(warnLines) != 2 {
		t.Fatalf("expected 2 warning log lines (one per failing provider), got %d:\n%s", len(warnLines), logs.String())
	}
}

func TestTwoPhaseBuildDefersSnapshotContentUntilWrite(t *testing.T) {
	var contentCalls atomic.Int32
	p := stubProvider{
		spec: ProviderSpec{
			Section: "snap",
			Variables: []VarSpec{
				{Name: "JAD_SNAP_FILE", Kind: VarSnapshot, Description: "Snapshot file.", ManifestKey: "snapshot"},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Snapshot("JAD_SNAP_FILE", "snap.json", func() ([]byte, error) {
				contentCalls.Add(1)
				return []byte(`{"ok":true}`), nil
			})
			return nil
		},
	}

	res := BuildWithOptions(Source{}, Options{Providers: []Provider{p}})
	if contentCalls.Load() != 0 {
		t.Fatalf("Build called snapshot content %d times, want 0", contentCalls.Load())
	}

	keyEnv := res.Env("\x00standby-dir\x00")
	if keyEnv["JAD_SNAP_FILE"] != filepath.Join("\x00standby-dir\x00", "snap.json") {
		t.Fatalf("placeholder env = %q", keyEnv["JAD_SNAP_FILE"])
	}
	if contentCalls.Load() != 0 {
		t.Fatalf("Env() called snapshot content %d times, want 0", contentCalls.Load())
	}

	dir := t.TempDir()
	wr := res.Write(dir)
	if len(wr.Unset) != 0 || len(wr.Errors) != 0 {
		t.Fatalf("Write() errors: %+v", wr)
	}
	if contentCalls.Load() != 1 {
		t.Fatalf("Write() called snapshot content %d times, want 1", contentCalls.Load())
	}

	// Verify no leftover temp files remain in dir.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"context.json", "snap.json"}) {
		t.Fatalf("dir entries = %v, want [context.json snap.json]", names)
	}
}

func TestSnapshotWriteFailureUnsetsOnlyFailedVariableAndUpdatesManifest(t *testing.T) {
	logger, logs := captureLogger()
	p := stubProvider{
		spec: ProviderSpec{
			Section: "snaps",
			Variables: []VarSpec{
				{Name: "JAD_OK_SNAP", Kind: VarSnapshot, Description: "Succeeds.", ManifestKey: "ok_snap"},
				{Name: "JAD_ERR_SNAP", Kind: VarSnapshot, Description: "Callback fails.", ManifestKey: "err_snap"},
				{Name: "JAD_PANIC_SNAP", Kind: VarSnapshot, Description: "Callback panics.", ManifestKey: "panic_snap"},
				{Name: "JAD_DISK_SNAP", Kind: VarSnapshot, Description: "Write fails.", ManifestKey: "disk_snap"},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Snapshot("JAD_OK_SNAP", "ok.json", func() ([]byte, error) { return []byte(`{"good":1}`), nil })
			out.Snapshot("JAD_ERR_SNAP", "err.json", func() ([]byte, error) { return nil, errors.New("encode failed") })
			out.Snapshot("JAD_PANIC_SNAP", "panic.json", func() ([]byte, error) { panic("snap panic") })
			out.Snapshot("JAD_DISK_SNAP", "disk.json", func() ([]byte, error) { return []byte(`{"disk":1}`), nil })
			return nil
		},
	}

	res := BuildWithOptions(Source{}, Options{
		Providers: []Provider{p},
		Logger:    logger,
		WriteFile: func(path string, data []byte) error {
			if filepath.Base(path) == "disk.json" {
				return errors.New("disk full")
			}
			return writeAtomicFile(path, data)
		},
	})

	dir := t.TempDir()
	wr := res.Write(dir)

	wantUnset := []string{"JAD_ERR_SNAP", "JAD_PANIC_SNAP", "JAD_DISK_SNAP"}
	if !slices.Equal(wr.Unset, wantUnset) {
		t.Fatalf("Unset = %v, want %v", wr.Unset, wantUnset)
	}
	if len(wr.Errors) != 3 {
		t.Fatalf("Errors = %+v, want 3", wr.Errors)
	}

	// ok.json and context.json were still written.
	if _, err := os.Stat(filepath.Join(dir, "ok.json")); err != nil {
		t.Fatalf("ok.json missing: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ContextFileBasename))
	if err != nil {
		t.Fatalf("context.json missing: %v", err)
	}

	var manifest struct {
		Snaps     map[string]any `json:"snaps"`
		Variables []VariableInfo `json:"variables"`
		Errors    []WriteError   `json:"errors"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if manifest.Snaps["ok_snap"] != filepath.Join(dir, "ok.json") {
		t.Errorf("ok_snap = %v", manifest.Snaps["ok_snap"])
	}
	for _, missingKey := range []string{"err_snap", "panic_snap", "disk_snap"} {
		if _, exists := manifest.Snaps[missingKey]; exists {
			t.Errorf("failed snapshot %s must not appear in manifest section", missingKey)
		}
	}
	if len(manifest.Errors) != 3 {
		t.Errorf("manifest.Errors = %+v, want 3", manifest.Errors)
	}

	varState := make(map[string]bool, len(manifest.Variables))
	for _, v := range manifest.Variables {
		varState[v.Name] = v.Set
	}
	if !varState["JAD_ENV_VERSION"] || !varState["JAD_CONTEXT_FILE"] || !varState["JAD_OK_SNAP"] {
		t.Errorf("expected version, context, ok_snap to be set: %+v", varState)
	}
	for _, name := range wantUnset {
		if varState[name] {
			t.Errorf("failed snapshot variable %s must have set=false in variables list", name)
		}
	}

	warnLines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(warnLines) != 3 {
		t.Fatalf("expected 3 warnings (one per failure), got %d:\n%s", len(warnLines), logs.String())
	}
}

func TestManifestWriteFailureUnsetsOnlyContextFile(t *testing.T) {
	logger, logs := captureLogger()
	p := stubProvider{
		spec: ProviderSpec{
			Section: "snap",
			Variables: []VarSpec{
				{Name: "JAD_SNAP_FILE", Kind: VarSnapshot, Description: "Snapshot file."},
				{Name: "JAD_VAL", Kind: VarValue, Description: "Value."},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Value("JAD_VAL", "1")
			out.Snapshot("JAD_SNAP_FILE", "snap.json", func() ([]byte, error) { return []byte(`{"ok":true}`), nil })
			return nil
		},
	}

	res := BuildWithOptions(Source{}, Options{
		Providers: []Provider{p},
		Logger:    logger,
		WriteFile: func(path string, data []byte) error {
			if filepath.Base(path) == ContextFileBasename {
				return errors.New("manifest write denied")
			}
			return writeAtomicFile(path, data)
		},
	})

	dir := t.TempDir()
	wr := res.Write(dir)
	if !slices.Equal(wr.Unset, []string{ContextFileName}) {
		t.Fatalf("Unset = %v, want [%s]", wr.Unset, ContextFileName)
	}
	if _, err := os.Stat(filepath.Join(dir, "snap.json")); err != nil {
		t.Fatalf("snap.json should still be written: %v", err)
	}
	if !strings.Contains(logs.String(), ContextFileBasename) {
		t.Fatalf("expected warning for manifest write failure, got %q", logs.String())
	}
}

func TestWriteRedactsSecretsInManifestAndSnapshots(t *testing.T) {
	secret := "sk-live-super-secret-value"
	p := stubProvider{
		spec: ProviderSpec{
			Section: "secrets",
			Variables: []VarSpec{
				{Name: "JAD_TEXT_SNAP", Kind: VarSnapshot, Description: "Text snapshot."},
				{Name: "JAD_JSON_SNAP", Kind: VarSnapshot, Description: "JSON snapshot."},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Manifest("env", map[string]string{"KEY": "plain"})
			out.Manifest("url", "https://user:pw@example.com/api")
			out.Manifest("raw_secret", secret)
			out.Snapshot("JAD_TEXT_SNAP", "prompt.txt", func() ([]byte, error) {
				return []byte("hello " + secret), nil
			})
			out.Snapshot("JAD_JSON_SNAP", "model.json", func() ([]byte, error) {
				return json.Marshal(src.Redact(map[string]any{
					"base_url":    "https://u:p@host/v1",
					"api_key_env": "MY_KEY",
					"secret":      secret,
				}))
			})
			return nil
		},
	}

	res := BuildWithOptions(Source{Secrets: []string{secret}}, Options{Providers: []Provider{p}})
	dir := t.TempDir()
	wr := res.Write(dir)
	if len(wr.Unset) != 0 || len(wr.Errors) != 0 {
		t.Fatalf("Write failed: %+v", wr)
	}

	for _, name := range []string{"context.json", "prompt.txt", "model.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", name, err)
		}
		text := string(data)
		for _, forbidden := range []string{secret, "user:pw", "u:p@", "plain"} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s leaked %q: %s", name, forbidden, text)
			}
		}
	}
}

func TestWriteIsReusableAndConcurrencySafe(t *testing.T) {
	var failFirst atomic.Bool
	failFirst.Store(true)

	p := stubProvider{
		spec: ProviderSpec{
			Section: "reusable",
			Variables: []VarSpec{
				{Name: "JAD_SNAP", Kind: VarSnapshot, Description: "Snapshot.", ManifestKey: "snap"},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Snapshot("JAD_SNAP", "snap.json", func() ([]byte, error) {
				if failFirst.Load() {
					return nil, errors.New("transient")
				}
				return []byte(`{"ok":true}`), nil
			})
			return nil
		},
	}

	res := BuildWithOptions(Source{}, Options{Providers: []Provider{p}})

	// First write fails (e.g. standby handover).
	dir1 := t.TempDir()
	wr1 := res.Write(dir1)
	if !slices.Equal(wr1.Unset, []string{"JAD_SNAP"}) {
		t.Fatalf("first Write Unset = %v, want [JAD_SNAP]", wr1.Unset)
	}

	// Second write succeeds (e.g. fresh retry) and must not retain errors from first write.
	failFirst.Store(false)
	dir2 := t.TempDir()
	wr2 := res.Write(dir2)
	if len(wr2.Unset) != 0 || len(wr2.Errors) != 0 {
		t.Fatalf("second Write failed: %+v", wr2)
	}
	raw, err := os.ReadFile(filepath.Join(dir2, ContextFileBasename))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), `"errors"`) {
		t.Fatalf("second Write retained errors from first Write: %s", raw)
	}

	// Concurrent Env + Write calls pass -race.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := t.TempDir()
			_ = res.Env(d)
			if wr := res.Write(d); len(wr.Unset) != 0 {
				t.Errorf("concurrent Write failed: %+v", wr)
			}
		}()
	}
	wg.Wait()
}

func TestSnapshotValidationAndDuplicateFilenames(t *testing.T) {
	logger, logs := captureLogger()
	p1 := stubProvider{
		spec: ProviderSpec{
			Section: "p1",
			Variables: []VarSpec{
				{Name: "JAD_SNAP_BAD_DIR", Kind: VarSnapshot, Description: "Bad slash."},
				{Name: "JAD_SNAP_BAD_CTX", Kind: VarSnapshot, Description: "Collides with context.json."},
				{Name: "JAD_SNAP_NIL_FN", Kind: VarSnapshot, Description: "Nil func."},
				{Name: "JAD_SNAP_VALID", Kind: VarSnapshot, Description: "Valid snapshot."},
			},
		},
		build: func(src Source, out *Builder) error {
			fn := func() ([]byte, error) { return []byte(`{"a":1}`), nil }
			out.Snapshot("JAD_SNAP_BAD_DIR", "sub/file.json", fn)
			out.Snapshot("JAD_SNAP_BAD_CTX", ContextFileBasename, fn)
			out.Snapshot("JAD_SNAP_NIL_FN", "nil.json", nil)
			out.Snapshot("JAD_SNAP_VALID", "shared.json", fn)
			return nil
		},
	}
	p2 := stubProvider{
		spec: ProviderSpec{
			Section: "p2",
			Variables: []VarSpec{
				{Name: "JAD_SNAP_DUP", Kind: VarSnapshot, Description: "Duplicate filename."},
			},
		},
		build: func(src Source, out *Builder) error {
			out.Snapshot("JAD_SNAP_DUP", "shared.json", func() ([]byte, error) { return []byte(`{"b":2}`), nil })
			return nil
		},
	}

	res := BuildWithOptions(Source{}, Options{Providers: []Provider{p1, p2}, Logger: logger})
	env := res.Env("/tmp/scratch")
	for _, omitted := range []string{"JAD_SNAP_BAD_DIR", "JAD_SNAP_BAD_CTX", "JAD_SNAP_NIL_FN", "JAD_SNAP_DUP"} {
		if _, exists := env[omitted]; exists {
			t.Errorf("%s should be unset", omitted)
		}
	}
	if env["JAD_SNAP_VALID"] != filepath.Join("/tmp/scratch", "shared.json") {
		t.Errorf("JAD_SNAP_VALID = %q", env["JAD_SNAP_VALID"])
	}
	if !strings.Contains(logs.String(), "duplicate snapshot file") {
		t.Errorf("expected duplicate snapshot warning, got %s", logs.String())
	}

	// Empty scratch dir Write() returns all active snapshots + JAD_CONTEXT_FILE in Unset.
	wr := res.Write("")
	if !slices.Equal(wr.Unset, []string{"JAD_SNAP_VALID", ContextFileName}) {
		t.Errorf("Write(\"\") Unset = %v", wr.Unset)
	}
	if envEmpty := res.Env(""); len(envEmpty) != 1 || envEmpty[EnvVersionName] != EnvVersion {
		t.Errorf("Env(\"\") = %v, want only JAD_ENV_VERSION", envEmpty)
	}
}

func TestManifestTopLevelKindAndPlanMode(t *testing.T) {
	cases := []struct {
		name         string
		src          Source
		wantKind     string
		wantPlanMode bool
		wantPlanEnv  string
	}{
		{
			name:         "profile plan off nil run",
			src:          Source{Run: nil, AgentDepth: 0, OwnerPlanMode: false},
			wantKind:     "profile",
			wantPlanMode: false,
			wantPlanEnv:  "0",
		},
		{
			name:         "profile plan on nil run",
			src:          Source{Run: nil, AgentDepth: 0, OwnerPlanMode: true},
			wantKind:     "profile",
			wantPlanMode: true,
			wantPlanEnv:  "1",
		},
		{
			name:         "subagent plan off with run",
			src:          Source{Run: &tools.RunInfo{}, AgentDepth: 1, OwnerPlanMode: false},
			wantKind:     "subagent",
			wantPlanMode: false,
			wantPlanEnv:  "0",
		},
		{
			name:         "subagent plan on nil run",
			src:          Source{Run: nil, AgentDepth: 2, OwnerPlanMode: true},
			wantKind:     "subagent",
			wantPlanMode: true,
			wantPlanEnv:  "1",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			coreRes := BuildWithOptions(tc.src, Options{Providers: []Provider{}})
			coreDir := t.TempDir()
			if wr := coreRes.Write(coreDir); len(wr.Errors) != 0 || len(wr.Unset) != 0 {
				t.Fatalf("core Write() = %+v", wr)
			}
			rawCore, err := os.ReadFile(filepath.Join(coreDir, ContextFileBasename))
			if err != nil {
				t.Fatalf("ReadFile(core context.json): %v", err)
			}
			var coreManifest struct {
				Kind     string `json:"kind"`
				PlanMode *bool  `json:"plan_mode"`
			}
			if err := json.Unmarshal(rawCore, &coreManifest); err != nil {
				t.Fatalf("Unmarshal(core context.json): %v", err)
			}
			if coreManifest.Kind != tc.wantKind {
				t.Errorf("core manifest kind = %q, want %q", coreManifest.Kind, tc.wantKind)
			}
			if coreManifest.PlanMode == nil || *coreManifest.PlanMode != tc.wantPlanMode {
				t.Errorf("core manifest plan_mode = %v, want %v", coreManifest.PlanMode, tc.wantPlanMode)
			}

			fullRes := BuildWithOptions(tc.src, Options{})
			fullDir := t.TempDir()
			if wr := fullRes.Write(fullDir); len(wr.Errors) != 0 || len(wr.Unset) != 0 {
				t.Fatalf("full Write() = %+v", wr)
			}
			env := fullRes.Env(fullDir)
			if env["JAD_AGENT_KIND"] != tc.wantKind {
				t.Errorf("JAD_AGENT_KIND = %q, want %q", env["JAD_AGENT_KIND"], tc.wantKind)
			}
			if env["JAD_PLAN_MODE"] != tc.wantPlanEnv {
				t.Errorf("JAD_PLAN_MODE = %q, want %q", env["JAD_PLAN_MODE"], tc.wantPlanEnv)
			}
			rawFull, err := os.ReadFile(filepath.Join(fullDir, ContextFileBasename))
			if err != nil {
				t.Fatalf("ReadFile(full context.json): %v", err)
			}
			var fullManifest struct {
				Kind     string `json:"kind"`
				PlanMode bool   `json:"plan_mode"`
				Run      struct {
					Kind     string `json:"kind"`
					PlanMode bool   `json:"plan_mode"`
				} `json:"run"`
			}
			if err := json.Unmarshal(rawFull, &fullManifest); err != nil {
				t.Fatalf("Unmarshal(full context.json): %v", err)
			}
			if fullManifest.Kind != env["JAD_AGENT_KIND"] || fullManifest.Run.Kind != env["JAD_AGENT_KIND"] {
				t.Errorf("manifest kind=%q run.kind=%q env=%q", fullManifest.Kind, fullManifest.Run.Kind, env["JAD_AGENT_KIND"])
			}
			if fullManifest.PlanMode != tc.wantPlanMode || fullManifest.Run.PlanMode != tc.wantPlanMode {
				t.Errorf("manifest plan_mode=%v run.plan_mode=%v want=%v", fullManifest.PlanMode, fullManifest.Run.PlanMode, tc.wantPlanMode)
			}
		})
	}
}
