package remoteapi

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func adminTablePath(t *testing.T) string { return filepath.Join(t.TempDir(), "auth", "tokens.json") }

func mustHash(t *testing.T, secret string) string {
	t.Helper()
	hash, err := HashToken(secret)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func requirePrivate(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("%s: mode %v (%v), want 0600", path, info, err)
	}
}

func TestHashTokenMatchesWhatAuthenticateCompares(t *testing.T) {
	const secret = "s3cret_0123456789abcdef0123456789abcdef"
	hash := mustHash(t, secret)
	if len(hash) != 64 || hash != strings.ToLower(hash) {
		t.Fatalf("hash = %q", hash)
	}
	if mustHash(t, "  "+secret+"\n") != hash {
		t.Fatal("the secret is trimmed before it is hashed, as Authenticate does")
	}
	if _, err := HashToken(" \t"); err == nil {
		t.Fatal("an empty secret was hashed")
	}
	path := adminTablePath(t)
	if err := IssueTokenRow(path, TokenRow{ID: "peer", SHA256: hash, Workspace: "w1", Actions: []string{"message"}, Profiles: []string{"*/*/*"}}); err != nil {
		t.Fatal(err)
	}
	table, err := NewTokenTable(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token, err := table.Authenticate("Bearer " + secret); err != nil || token.ID != "peer" || token.Workspace != "w1" {
		t.Fatalf("Authenticate = %+v %v", token, err)
	}
}

func TestIssueCreatesAPrivateTableThatParsesAndMatchesTheSchema(t *testing.T) {
	path := adminTablePath(t)
	row := TokenRow{ID: "peer", SHA256: strings.ToUpper(mustHash(t, "a-secret")), Workspace: "w1", Expires: "2030-01-02T03:04:05Z", Profiles: []string{"main/review/*"}, Actions: []string{"message", "status"}, MaxHops: 2}
	if err := IssueTokenRow(path, row); err != nil {
		t.Fatal(err)
	}
	requirePrivate(t, path)
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(filepath.Dir(path)); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("folder mode = %v %v, want 0700", info, err)
		}
	}
	data, _ := os.ReadFile(path)
	if _, err := ParseTokens(data); err != nil {
		t.Fatal(err)
	}
	schema, err := jsonschema.NewCompiler().Compile(filepath.Join("..", "..", "..", "sample", "schemes", "remotes", "tokens.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(value); err != nil {
		t.Fatalf("the written table is not valid for tokens.schema.json: %v\n%s", err, data)
	}
	rows, err := LoadTokenRows(path)
	if err != nil || len(rows) != 1 || rows[0].SHA256 != strings.ToLower(row.SHA256) || rows[0].MaxHops != 2 {
		t.Fatalf("rows = %+v %v", rows, err)
	}
	if err := IssueTokenRow(path, TokenRow{ID: "peer", SHA256: mustHash(t, "other"), Workspace: "w1"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("a duplicate id: %v", err)
	}
	if err := IssueTokenRow(path, TokenRow{ID: "second", SHA256: mustHash(t, "a-secret"), Workspace: "w1"}); err == nil || !strings.Contains(err.Error(), "already has this sha256") {
		t.Fatalf("a duplicate sha256: %v", err)
	}
	if rows, _ := LoadTokenRows(path); len(rows) != 1 {
		t.Fatalf("a refused issue changed the table: %+v", rows)
	}
}

func TestInvalidRowsAreRefusedAndTheTableIsLeftAlone(t *testing.T) {
	path := adminTablePath(t)
	if err := IssueTokenRow(path, TokenRow{ID: "peer", SHA256: mustHash(t, "x"), Workspace: "w1"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	for name, row := range map[string]TokenRow{
		"no workspace": {ID: "a", SHA256: mustHash(t, "a")},
		"bad id":       {ID: "_a", SHA256: mustHash(t, "a"), Workspace: "w1"},
		"bad action":   {ID: "a", SHA256: mustHash(t, "a"), Workspace: "w1", Actions: []string{"agents"}},
		"bad glob":     {ID: "a", SHA256: mustHash(t, "a"), Workspace: "w1", Profiles: []string{"w1:s/c/p"}},
		"bad expires":  {ID: "a", SHA256: mustHash(t, "a"), Workspace: "w1", Expires: "tomorrow"},
		"negative hop": {ID: "a", SHA256: mustHash(t, "a"), Workspace: "w1", MaxHops: -1},
		"bad hash":     {ID: "a", SHA256: "abc", Workspace: "w1"},
	} {
		if err := IssueTokenRow(path, row); err == nil {
			t.Errorf("%s: issued", name)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatalf("a refused row changed the table:\n%s", after)
	}
	if entries, _ := os.ReadDir(filepath.Dir(path)); len(entries) != 1 {
		t.Fatalf("a temporary file was left: %v", entries)
	}
}

func TestRotateKeepsTheGrantAndChangesTheHash(t *testing.T) {
	path := adminTablePath(t)
	old, fresh := mustHash(t, "old-secret"), mustHash(t, "new-secret")
	if err := IssueTokenRow(path, TokenRow{ID: "peer", SHA256: old, Workspace: "w1", Expires: "2030-01-02T03:04:05Z", Profiles: []string{"a/b/*"}, Actions: []string{"message"}, MaxHops: 1, Revoked: true}); err != nil {
		t.Fatal(err)
	}
	if err := IssueTokenRow(path, TokenRow{ID: "other", SHA256: mustHash(t, "third"), Workspace: "w2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := RotateTokenRow(path, "peer", mustHash(t, "third"), false); err == nil {
		t.Fatal("rotated onto another row's hash")
	}
	if _, err := RotateTokenRow(path, "ghost", fresh, false); !errors.Is(err, ErrNoTokenRow) {
		t.Fatalf("ghost: %v", err)
	}
	row, err := RotateTokenRow(path, "peer", fresh, false)
	if err != nil || row.SHA256 != fresh || !row.Revoked {
		t.Fatalf("rotate = %+v %v: a rotation keeps revoked unless it is asked to clear it", row, err)
	}
	row, err = RotateTokenRow(path, "peer", old, true)
	if err != nil || row.Revoked || row.Workspace != "w1" || row.MaxHops != 1 || row.Expires != "2030-01-02T03:04:05Z" || len(row.Profiles) != 1 || len(row.Actions) != 1 {
		t.Fatalf("unrevoke rotate = %+v %v", row, err)
	}
	requirePrivate(t, path)
}

func TestRevokeSetsTheFlagOrRemovesTheRow(t *testing.T) {
	path := adminTablePath(t)
	for _, id := range []string{"a", "b"} {
		if err := IssueTokenRow(path, TokenRow{ID: id, SHA256: mustHash(t, id), Workspace: "w1"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := RevokeTokenRow(path, "a", false); err != nil {
		t.Fatal(err)
	}
	rows, _ := LoadTokenRows(path)
	if len(rows) != 2 || !rows[0].Revoked || rows[1].Revoked {
		t.Fatalf("rows = %+v", rows)
	}
	if err := RevokeTokenRow(path, "a", true); err != nil {
		t.Fatal(err)
	}
	if err := RevokeTokenRow(path, "a", false); !errors.Is(err, ErrNoTokenRow) {
		t.Fatalf("a removed row: %v", err)
	}
	if err := RevokeTokenRow(path, "b", true); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"tokens": []`) {
		t.Fatalf("an empty table must be written with tokens: [], got %s", data)
	}
	if _, err := ParseTokens(data); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateChangesOnlyTheFieldsGiven(t *testing.T) {
	path := adminTablePath(t)
	hash := mustHash(t, "x")
	if err := IssueTokenRow(path, TokenRow{ID: "peer", SHA256: hash, Workspace: "w1", Expires: "2030-01-02T03:04:05Z", Profiles: []string{"a/b/*"}, Actions: []string{"message"}, MaxHops: 3}); err != nil {
		t.Fatal(err)
	}
	workspace, none, revoked := "w2", "", true
	profiles, actions := []string{"x/y/*", "x/z/*"}, []string{"status", "stop"}
	hops := 0
	row, err := UpdateTokenRow(path, "peer", TokenUpdate{Workspace: &workspace, Profiles: &profiles, Actions: &actions, Expires: &none, MaxHops: &hops, Revoked: &revoked})
	if err != nil {
		t.Fatal(err)
	}
	if row.SHA256 != hash || row.Workspace != "w2" || row.Expires != "" || row.MaxHops != 0 || !row.Revoked || len(row.Profiles) != 2 || len(row.Actions) != 2 {
		t.Fatalf("row = %+v", row)
	}
	row, err = UpdateTokenRow(path, "peer", TokenUpdate{})
	if err != nil || row.Workspace != "w2" || row.SHA256 != hash {
		t.Fatalf("an empty update = %+v %v", row, err)
	}
	empty := []string{}
	if row, err = UpdateTokenRow(path, "peer", TokenUpdate{Profiles: &empty}); err != nil || len(row.Profiles) != 0 {
		t.Fatalf("clearing profiles = %+v %v", row, err)
	}
	bad := "-no"
	if _, err := UpdateTokenRow(path, "peer", TokenUpdate{Workspace: &bad}); err == nil {
		t.Fatal("an invalid workspace was written")
	}
	if _, err := UpdateTokenRow(path, "ghost", TokenUpdate{}); !errors.Is(err, ErrNoTokenRow) {
		t.Fatalf("ghost: %v", err)
	}
	if rows, _ := LoadTokenRows(path); rows[0].Workspace != "w2" {
		t.Fatalf("a refused update changed the table: %+v", rows)
	}
}

func TestLoadTokenRowsReportsAMissingAndABrokenTable(t *testing.T) {
	path := adminTablePath(t)
	if _, err := LoadTokenRows(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"tokens":[{"id":"a","sha256":"`+mustHash(t, "a")+`"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTokenRows(path); err == nil || !strings.Contains(err.Error(), "workspace is required") {
		t.Fatalf("legacy table: %v", err)
	}
	if err := IssueTokenRow(path, TokenRow{ID: "b", SHA256: mustHash(t, "b"), Workspace: "w1"}); err == nil {
		t.Fatal("a row was added to a table the server would refuse")
	}
}

func TestRepairBringsALegacyTableUpToDate(t *testing.T) {
	path := adminTablePath(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	legacy := `{"schema_version":1,"tokens":[
	  {"id":"a","sha256":"` + strings.ToUpper(mustHash(t, "a")) + `","agents":["main/x/*/y"],"actions":["message"],"profiles":["*/*/*"]},
	  {"id":"b","sha256":"` + mustHash(t, "b") + `","workspace":"keep","agents":[]},
	  {"id":"c","sha256":"` + mustHash(t, "c") + `"}
	]}`
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RepairTokenTable(path, ""); err == nil || !strings.Contains(err.Error(), "fill-missing-workspace") {
		t.Fatalf("no default workspace: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != legacy {
		t.Fatal("a refused repair changed the table")
	}
	summary, err := RepairTokenTable(path, "w1")
	if err != nil || summary != (RepairSummary{Rows: 3, AgentsRemoved: 2, WorkspaceFilled: 2}) {
		t.Fatalf("summary = %+v %v", summary, err)
	}
	requirePrivate(t, path)
	rows, err := LoadTokenRows(path)
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows = %+v %v", rows, err)
	}
	if rows[0].Workspace != "w1" || rows[1].Workspace != "keep" || rows[2].Workspace != "w1" || rows[0].SHA256 != mustHash(t, "a") || rows[0].Actions[0] != "message" {
		t.Fatalf("rows = %+v", rows)
	}
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "agents") {
		t.Fatalf("agents survived: %s", data)
	}
	again, err := RepairTokenTable(path, "w1")
	if err != nil || again.Changed() || again.Rows != 3 {
		t.Fatalf("a current table: %+v %v", again, err)
	}
}

func TestRepairRefusesWhatItDoesNotUnderstand(t *testing.T) {
	path := adminTablePath(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"not json":      `{"tokens":`,
		"unknown key":   `{"tokens":[{"id":"a","sha256":"` + mustHash(t, "a") + `","extra":1}]}`,
		"top-level key": `{"agents":[],"tokens":[]}`,
		"bad value":     `{"tokens":[{"id":"a","sha256":"abc","agents":[]}]}`,
		"duplicate id":  `{"tokens":[{"id":"a","sha256":"` + mustHash(t, "a") + `","agents":[]},{"id":"a","sha256":"` + mustHash(t, "b") + `"}]}`,
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := RepairTokenTable(path, "w1"); err == nil {
			t.Errorf("%s: repaired", name)
		}
		if after, _ := os.ReadFile(path); string(after) != content {
			t.Errorf("%s: the table was changed", name)
		}
	}
	if _, err := RepairTokenTable(filepath.Join(t.TempDir(), "none.json"), "w1"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing: %v", err)
	}
}

func TestRowsAreWrittenWithoutEmptyOptionalFields(t *testing.T) {
	path := adminTablePath(t)
	if err := IssueTokenRow(path, TokenRow{ID: "a", SHA256: mustHash(t, "a"), Workspace: "w1"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	for _, field := range []string{"expires", "revoked", "profiles", "actions", "max_hops", "null"} {
		if strings.Contains(string(data), field) {
			t.Errorf("%q was written for an empty field: %s", field, data)
		}
	}
}
