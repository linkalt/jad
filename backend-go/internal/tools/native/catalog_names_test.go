package native

import (
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

func TestNativeToolConfiguredKnowsProfileMessage(t *testing.T) {
	if !nativeToolConfigured(sessionfs.SessionConfig{NativeProfileMessage: &sessionfs.NativeProfileMessageSettings{}}, "profile_message") {
		t.Fatal("profile_message is not seen as configured")
	}
	if nativeToolConfigured(sessionfs.SessionConfig{}, "profile_message") {
		t.Fatal("profile_message is seen as configured on an empty config")
	}
}

func TestNativeToolConfiguredKnowsToolSmith(t *testing.T) {
	if !nativeToolConfigured(sessionfs.SessionConfig{NativeToolSmith: &sessionfs.NativeToolSmithSettings{}}, "tool_smith") {
		t.Fatal("tool_smith is not seen as configured")
	}
	if nativeToolConfigured(sessionfs.SessionConfig{}, "tool_smith") {
		t.Fatal("tool_smith is seen as configured on an empty config")
	}
}

// Every name the loader accepts under tools.native has exactly one Native* settings
// field in SessionConfig, and nativeToolConfigured sees that field.
func TestNativeToolConfiguredCoversEveryRegisteredName(t *testing.T) {
	names := sessionfs.NativeToolNames()
	configType := reflect.TypeOf(sessionfs.SessionConfig{})
	var fields []int
	for index := 0; index < configType.NumField(); index++ {
		field := configType.Field(index)
		if strings.HasPrefix(field.Name, "Native") && field.Type.Kind() == reflect.Pointer && strings.HasSuffix(field.Type.Elem().Name(), "Settings") {
			fields = append(fields, index)
		}
	}
	if len(fields) != len(names) {
		t.Fatalf("SessionConfig has %d Native*Settings fields, NativeToolNames has %d names", len(fields), len(names))
	}
	for _, index := range fields {
		config := reflect.New(configType).Elem()
		config.Field(index).Set(reflect.New(configType.Field(index).Type.Elem()))
		var configured []string
		for _, name := range names {
			if nativeToolConfigured(config.Interface().(sessionfs.SessionConfig), name) {
				configured = append(configured, name)
			}
		}
		if len(configured) != 1 {
			t.Errorf("field %s is seen as configured by %v, want exactly one name", configType.Field(index).Name, configured)
		}
	}
}

// Every name the loader accepts under tools.extension has exactly one Extension* settings
// field in SessionConfig, and extensionToolConfigured sees that field.
func TestExtensionToolConfiguredCoversEveryRegisteredName(t *testing.T) {
	names := sessionfs.ExtensionToolNames()
	configType := reflect.TypeOf(sessionfs.SessionConfig{})
	var fields []int
	for index := 0; index < configType.NumField(); index++ {
		field := configType.Field(index)
		if strings.HasPrefix(field.Name, "Extension") && field.Type.Kind() == reflect.Pointer && strings.HasSuffix(field.Type.Elem().Name(), "Settings") {
			fields = append(fields, index)
		}
	}
	if len(fields) != len(names) {
		t.Fatalf("SessionConfig has %d Extension*Settings fields, ExtensionToolNames has %d names", len(fields), len(names))
	}
	seen := make(map[string]string, len(fields))
	for _, index := range fields {
		config := reflect.New(configType).Elem()
		config.Field(index).Set(reflect.New(configType.Field(index).Type.Elem()))
		settings := config.Interface().(sessionfs.SessionConfig)
		var configured []string
		for _, name := range names {
			if extensionToolConfigured(settings, name) {
				configured = append(configured, name)
			}
		}
		if len(configured) != 1 {
			t.Errorf("field %s is seen as configured by %v, want exactly one name", configType.Field(index).Name, configured)
			continue
		}
		if prev, exists := seen[configured[0]]; exists {
			t.Errorf("fields %s and %s both map to extension tool %s", prev, configType.Field(index).Name, configured[0])
		}
		seen[configured[0]] = configType.Field(index).Name
		for _, nativeName := range sessionfs.NativeToolNames() {
			if nativeToolConfigured(settings, nativeName) {
				t.Errorf("extension field %s is also seen as native tool %s", configType.Field(index).Name, nativeName)
			}
		}
		if extensionToolConfigured(settings, "unknown_extension_tool") {
			t.Errorf("extensionToolConfigured(%s, unknown) = true, want false", configType.Field(index).Name)
		}
	}
	for _, name := range names {
		if extensionToolConfigured(sessionfs.SessionConfig{}, name) {
			t.Errorf("extensionToolConfigured(empty, %s) = true, want false", name)
		}
	}
}
