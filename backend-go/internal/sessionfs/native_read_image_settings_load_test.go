package sessionfs

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

func TestLoadSessionConfigReadImageHasItsOwnPathsAndNotTheFilePolicy(t *testing.T) {
	location, fixture := layoutLocation(t, layouttest.Spec{Extension: map[string]any{
		"read_image": map[string]any{"max_image_bytes": 777, "paths": map[string]any{"allow": []any{"pictures"}, "deny": []any{"private"}}},
	}, Settings: map[string]any{"session_files": map[string]any{"paths": map[string]any{"allow": []any{"allowed"}}}}})
	config, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatalf("LoadSessionConfig() error = %v", err)
	}
	if config.ExtensionReadImage == nil || config.ExtensionReadImage.MaxImageBytes != 777 {
		t.Fatalf("extension.read_image = %+v", config.ExtensionReadImage)
	}
	want := []NativePathRule{{Action: "allow", Path: filepath.Join(fixture.GlobalDir, "pictures")}, {Action: "deny", Path: filepath.Join(fixture.GlobalDir, "private")}}
	if !reflect.DeepEqual(config.ExtensionReadImage.Policy.Paths, want) {
		t.Fatalf("read_image policy %+v, want its own %+v", config.ExtensionReadImage.Policy.Paths, want)
	}
	if reflect.DeepEqual(config.FilePolicy.Paths, want) {
		t.Fatalf("session_files policy %+v follows read_image", config.FilePolicy.Paths)
	}
}

func TestLoadSessionConfigReadImageWithoutPathsDoesNotTakeTheFilePolicy(t *testing.T) {
	location, _ := layoutLocation(t, layouttest.Spec{Extension: map[string]any{
		"read_image": map[string]any{},
	}, Settings: map[string]any{"session_files": map[string]any{"paths": map[string]any{"allow": []any{"allowed"}}}}})
	config, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(config.ExtensionReadImage.Policy.Paths) != 0 || len(config.FilePolicy.Paths) != 1 {
		t.Fatalf("read_image %+v, session_files %+v", config.ExtensionReadImage.Policy.Paths, config.FilePolicy.Paths)
	}
}

func TestLoadSessionConfigReadImageWorksAlone(t *testing.T) {
	location, _ := layoutLocation(t, layouttest.Spec{Extension: map[string]any{"read_image": map[string]any{}}})
	config, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatalf("LoadSessionConfig() error = %v", err)
	}
	if config.ExtensionReadImage == nil || config.ExtensionReadImage.MaxImageBytes != 5*1024*1024 {
		t.Fatalf("read_image %+v", config.ExtensionReadImage)
	}
}

func TestLoadSessionConfigReadImageIsOffUnlessConfigured(t *testing.T) {
	location, _ := layoutLocation(t, layouttest.Spec{Native: map[string]any{"exec": map[string]any{}}})
	config, err := LoadSessionConfig(location, "", "")
	if err != nil || config.ExtensionReadImage != nil {
		t.Fatalf("read_image = %+v, err=%v; want off", config.ExtensionReadImage, err)
	}
}

func TestLoadSessionConfigRejectsBadReadImageKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		value any
		want  string
	}{
		"unknown key": {map[string]any{"path": "x"}, "tools.extension.read_image.path is not supported"},
		"bad paths":   {map[string]any{"paths": []any{"/x"}}, "tools.extension.read_image.paths"},
	} {
		t.Run(name, func(t *testing.T) {
			location, _ := layoutLocation(t, layouttest.Spec{Extension: map[string]any{"read_image": tc.value}})
			_, err := LoadSessionConfig(location, "", "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
