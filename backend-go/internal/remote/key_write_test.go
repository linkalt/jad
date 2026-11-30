package remote

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestGenerateTokenIsLongRandomAndAccepted(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		token, err := GenerateToken()
		if err != nil {
			t.Fatal(err)
		}
		if len(token) != 43 || !validToken(token) || strings.ContainsAny(token, "+/=") {
			t.Fatalf("token %q is not 43 unpadded base64url characters", token)
		}
		if seen[token] {
			t.Fatalf("token %q repeated", token)
		}
		seen[token] = true
	}
}

func TestWriteKeyFileWritesAKeyTheSessionLoadAndTheClientRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth", "keys", "box.json")
	token, _ := GenerateToken()
	if err := WriteKeyFile(path, "box", token, "", false); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		for _, check := range []struct {
			path string
			want os.FileMode
		}{{path, 0o600}, {filepath.Dir(path), 0o700}, {filepath.Dir(filepath.Dir(path)), 0o700}} {
			if info, err := os.Stat(check.path); err != nil || info.Mode().Perm() != check.want {
				t.Errorf("%s: %v %v, want %v", check.path, info, err, check.want)
			}
		}
	}
	binding, tokenEnv, err := KeyInfo("box", path)
	if err != nil || binding != "box" || tokenEnv != "" {
		t.Fatalf("KeyInfo = %q %q %v", binding, tokenEnv, err)
	}
	if got, err := KeyBinding("box", path); err != nil || got != "box" {
		t.Fatalf("KeyBinding = %q %v", got, err)
	}
	got, err := Entry{Name: "box", KeyName: "box", KeyFile: path}.keyToken(nil)
	if err != nil || got != token {
		t.Fatalf("keyToken = %q %v", got, err)
	}
	var raw map[string]any
	data, _ := os.ReadFile(path)
	if err := json.Unmarshal(data, &raw); err != nil || raw["schema_version"] != float64(1) || raw["kind"] != "remote_key" {
		t.Fatalf("file = %s", data)
	}
	if _, has := raw["token_env"]; has {
		t.Fatalf("an empty token_env was written (the schema refuses it): %s", data)
	}
}

func TestWriteKeyFileWithTokenEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), "box.json")
	if err := WriteKeyFile(path, "box", "", "JAD_REMOTE_BOX", false); err != nil {
		t.Fatal(err)
	}
	if _, tokenEnv, err := KeyInfo("box", path); err != nil || tokenEnv != "JAD_REMOTE_BOX" {
		t.Fatalf("KeyInfo = %q %v", tokenEnv, err)
	}
	token, _ := GenerateToken()
	got, err := Entry{Name: "box", KeyName: "box", KeyFile: path}.keyToken(func(name string) string {
		if name != "JAD_REMOTE_BOX" {
			t.Errorf("read %s", name)
		}
		return token
	})
	if err != nil || got != token {
		t.Fatalf("keyToken = %q %v", got, err)
	}
	data, _ := os.ReadFile(path)
	if strings.Contains(string(data), `"token"`) {
		t.Fatalf("an empty token was written: %s", data)
	}
}

func TestWriteKeyFileRefusesWhatALoadWouldRefuseAndNeverEchoesTheToken(t *testing.T) {
	good, _ := GenerateToken()
	for name, test := range map[string]struct {
		binding, token, env string
	}{
		"no secret":        {"box", "", ""},
		"both":             {"box", good, "JAD_REMOTE_X"},
		"short token":      {"box", "tooshort", ""},
		"token with space": {"box", good[:20] + " " + good[20:], ""},
		"foreign env":      {"box", "", "OPENAI_API_KEY"},
		"no binding":       {"", good, ""},
		"bad binding":      {"a/b", good, ""},
	} {
		path := filepath.Join(t.TempDir(), "k.json")
		err := WriteKeyFile(path, test.binding, test.token, test.env, false)
		if err == nil {
			t.Errorf("%s: written", name)
			continue
		}
		if test.token != "" && strings.Contains(err.Error(), strings.TrimSpace(test.token)) {
			t.Errorf("%s: the error names the token: %v", name, err)
		}
		if _, statErr := os.Stat(path); statErr == nil {
			t.Errorf("%s: a file was left", name)
		}
	}
}

func TestWriteKeyFileReplacesOnlyWithForce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.json")
	first, _ := GenerateToken()
	second, _ := GenerateToken()
	if err := WriteKeyFile(path, "box", first, "", false); err != nil {
		t.Fatal(err)
	}
	if err := WriteKeyFile(path, "box", second, "", false); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("err = %v, want ErrKeyExists", err)
	}
	if got, _ := (Entry{Name: "box", KeyName: "k", KeyFile: path}).keyToken(nil); got != first {
		t.Fatal("a refused write changed the key")
	}
	if err := WriteKeyFile(path, "box", second, "", true); err != nil {
		t.Fatal(err)
	}
	if got, _ := (Entry{Name: "box", KeyName: "k", KeyFile: path}).keyToken(nil); got != second {
		t.Fatal("force did not replace the key")
	}
}

func TestCheckKeyFieldsAgreesWithWriteKeyFile(t *testing.T) {
	for name, test := range map[string]struct {
		binding, env string
		ok           bool
	}{
		"token key":   {"box", "", true},
		"env key":     {"box", "JAD_REMOTE_BOX", true},
		"bad binding": {"a/b", "", false},
		"foreign env": {"box", "PATH", false},
	} {
		if err := CheckKeyFields(test.binding, test.env); (err == nil) != test.ok {
			t.Errorf("%s: CheckKeyFields = %v", name, err)
		}
	}
}

// What WriteKeyFile writes is a document remote-key.schema.json takes.
func TestWrittenKeysMatchTheKeySchema(t *testing.T) {
	schema, err := jsonschema.NewCompiler().Compile(filepath.Join("..", "..", "..", "sample", "schemes", "remotes", "remote-key.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	token, _ := GenerateToken()
	for name, fields := range map[string][2]string{"token": {token, ""}, "token_env": {"", "JAD_REMOTE_BOX"}} {
		path := filepath.Join(t.TempDir(), "k.json")
		if err := WriteKeyFile(path, "box", fields[0], fields[1], false); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(path)
		var value any
		if err := json.Unmarshal(data, &value); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(value); err != nil {
			t.Errorf("%s key: %v\n%s", name, err, data)
		}
	}
}
