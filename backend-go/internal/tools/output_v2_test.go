package tools

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRenderIgnoresMeta(t *testing.T) {
	exit := 7
	got, err := Render(Result{
		Meta: ToolMeta{
			V:        1,
			OK:       false,
			Code:     "SENTINEL_META_CODE",
			Status:   StatusForbidden,
			ExitCode: &exit,
			Signal:   "SENTINEL_SIG",
			State:    "SENTINEL_STATE",
		},
	})
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if got != "{}\n" {
		t.Fatalf("Render() = %q, want %q", got, "{}\n")
	}
	if strings.Contains(got, "SENTINEL") {
		t.Fatalf("Render() leaked sentinel value: %q", got)
	}
}

func TestRenderHeadOrderingAndGating(t *testing.T) {
	t.Run("full canonical order", func(t *testing.T) {
		got, err := Render(Result{
			Error: "bad_input",
			Msg:   "use one of the allowed verbs",
			Retry: true,
			Fix:   map[string]any{"allowed": []string{"get", "list"}},
			Head: []Information{
				{Key: "custom_first", Value: "a"},
				{Key: "ignored", Value: []string{"foo"}},
				{Key: "user", Value: "hi"},
				{Key: "pending", Value: 2},
				{Key: "signal", Value: "TERM"},
				{Key: "exit", Value: 1},
				{Key: "run", Value: "bg-1"},
				{Key: "cut", Value: true},
				{Key: "next", Value: map[string]any{"cursor": "c2"}},
				{Key: "custom_second", Value: 99},
			},
			Body: "AQID",
			Enc:  "base64",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		want := `{"error":"bad_input","msg":"use one of the allowed verbs","retry":true,"fix":{"allowed":["get","list"]},"next":{"cursor":"c2"},"cut":true,"run":"bg-1","exit":1,"signal":"TERM","pending":2,"user":"hi","ignored":["foo"],"custom_first":"a","custom_second":99,"enc":"base64"}` + "\nAQID"
		if got != want {
			t.Fatalf("Render() =\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("msg retry fix gated on error", func(t *testing.T) {
		got, err := Render(Result{
			Msg:   "should not emit",
			Retry: true,
			Fix:   map[string]any{"a": 1},
			Enc:   "utf8",
			Body:  "ok",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		want := "{}\nok"
		if got != want {
			t.Fatalf("Render() = %q, want %q", got, want)
		}
	})
}

func TestRenderHeadCollisions(t *testing.T) {
	cases := []struct {
		name string
		res  Result
	}{
		{
			name: "duplicate non-zero key",
			res:  Result{Head: []Information{{Key: "path", Value: "a"}, {Key: "path", Value: "b"}}},
		},
		{
			name: "duplicate zero key",
			res:  Result{Head: []Information{{Key: "path", Value: ""}, {Key: "path", Value: ""}}},
		},
		{
			name: "reserved error",
			res:  Result{Head: []Information{{Key: "error", Value: "x"}}},
		},
		{
			name: "reserved msg",
			res:  Result{Head: []Information{{Key: "msg", Value: "x"}}},
		},
		{
			name: "reserved retry",
			res:  Result{Head: []Information{{Key: "retry", Value: true}}},
		},
		{
			name: "reserved fix",
			res:  Result{Head: []Information{{Key: "fix", Value: "x"}}},
		},
		{
			name: "reserved enc",
			res:  Result{Head: []Information{{Key: "enc", Value: "base64"}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Render(tc.res); err == nil {
				t.Fatalf("Render() expected collision error for %s, got nil", tc.name)
			}
		})
	}
}

func TestRenderHeadZeroOmission(t *testing.T) {
	var nilIntPtr *int
	zeroInt := 0
	emptyStr := ""

	got, err := Render(Result{
		Head: []Information{
			{Key: "nil_val", Value: nil},
			{Key: "empty_str", Value: ""},
			{Key: "false_bool", Value: false},
			{Key: "zero_int", Value: 0},
			{Key: "zero_int64", Value: int64(0)},
			{Key: "zero_uint", Value: uint(0)},
			{Key: "zero_float", Value: 0.0},
			{Key: "zero_json_num", Value: json.Number("0")},
			{Key: "zero_json_num_decimal", Value: json.Number("0.0")},
			{Key: "empty_json_num", Value: json.Number("")},
			{Key: "nil_slice", Value: []string(nil)},
			{Key: "empty_slice", Value: []string{}},
			{Key: "nil_map", Value: map[string]any(nil)},
			{Key: "empty_map", Value: map[string]any{}},
			{Key: "nil_ptr", Value: nilIntPtr},
			{Key: "exit", Value: &zeroInt},
			{Key: "ptr_empty_str", Value: &emptyStr},
			{Key: "nonzero_json_num", Value: json.Number("42")},
		},
	})
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	want := `{"exit":0,"ptr_empty_str":"","nonzero_json_num":42}` + "\n"
	if got != want {
		t.Fatalf("Render() = %q, want %q", got, want)
	}
}

func TestRenderFraming(t *testing.T) {
	t.Run("empty result", func(t *testing.T) {
		got, err := Render(Result{})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if got != "{}\n" {
			t.Fatalf("got %q, want %q", got, "{}\n")
		}
	})

	t.Run("body without trailing newline stays without trailing newline", func(t *testing.T) {
		got, err := Render(Result{Body: "alpha\nbeta"})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if got != "{}\nalpha\nbeta" {
			t.Fatalf("got %q, want %q", got, "{}\nalpha\nbeta")
		}
	})

	t.Run("body with trailing newline keeps trailing newline", func(t *testing.T) {
		got, err := Render(Result{Body: "alpha\n"})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if got != "{}\nalpha\n" {
			t.Fatalf("got %q, want %q", got, "{}\nalpha\n")
		}
	})
}

func TestJoinBodyAndNotes(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		notes []string
		want  string
	}{
		{name: "no notes empty body", body: "", notes: nil, want: ""},
		{name: "no notes non-empty body", body: "abc", notes: nil, want: "abc"},
		{name: "only empty notes", body: "abc", notes: []string{"", ""}, want: "abc"},
		{name: "empty body single note", body: "", notes: []string{"n1"}, want: "n1"},
		{name: "empty body multiple notes", body: "", notes: []string{"n1", "n2"}, want: "n1\n\nn2"},
		{name: "body ending with newline", body: "abc\n", notes: []string{"n1", "n2"}, want: "abc\n\nn1\n\nn2"},
		{name: "body without newline", body: "abc", notes: []string{"n1", "n2"}, want: "abc\n\nn1\n\nn2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := joinBodyAndNotes(tc.body, tc.notes); got != tc.want {
				t.Fatalf("joinBodyAndNotes(%q, %v) = %q, want %q", tc.body, tc.notes, got, tc.want)
			}
		})
	}

	got, err := Render(Result{Body: "line\n", Notes: []string{"n1", "n2"}})
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if got != "{}\nline\n\nn1\n\nn2" {
		t.Fatalf("Render() = %q, want %q", got, "{}\nline\n\nn1\n\nn2")
	}
}

func TestRenderEscaping(t *testing.T) {
	got, err := Render(Result{
		Error: "bad",
		Msg:   "a<b&c>d\ne\u2028f\u2029g",
		Head: []Information{
			{Key: "note", Value: "1<2&3>4\nline2\u2028sep"},
		},
	})
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	line1, rest, hasNL := strings.Cut(got, "\n")
	if !hasNL || rest != "" {
		t.Fatalf("expected single head line ending in \\n, got %q", got)
	}
	wantLine1 := `{"error":"bad","msg":"a<b&c>d\ne` + "\u2028" + `f` + "\u2029" + `g","note":"1<2&3>4\nline2` + "\u2028" + `sep"}`
	if line1 != wantLine1 {
		t.Fatalf("line1 = %q, want %q", line1, wantLine1)
	}
}

func TestFailHelper(t *testing.T) {
	res := Fail("path_outside_workspace", "outside root", Information{Key: "path", Value: "../secret"})
	if res.Error != "path_outside_workspace" || res.Msg != "outside root" {
		t.Fatalf("Fail fields = %+v", res)
	}
	if res.Meta.V != 1 || res.Meta.OK || res.Meta.Code != "path_outside_workspace" || res.Meta.Status != StatusError {
		t.Fatalf("Fail Meta = %+v", res.Meta)
	}
	got, err := Render(res)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if got != `{"error":"path_outside_workspace","msg":"outside root","path":"../secret"}`+"\n" {
		t.Fatalf("Render() = %q", got)
	}
}

func TestToolMetaJSONTags(t *testing.T) {
	exit := 0
	raw, err := json.Marshal(ToolMeta{
		V:        1,
		OK:       true,
		Code:     "",
		Status:   StatusOK,
		ExitCode: &exit,
		Signal:   "INT",
		State:    "done",
	})
	if err != nil {
		t.Fatalf("json.Marshal(ToolMeta) error = %v", err)
	}
	want := `{"v":1,"ok":true,"status":"ok","exit_code":0,"signal":"INT","state":"done"}`
	if string(raw) != want {
		t.Fatalf("ToolMeta JSON = %s, want %s", raw, want)
	}

	rawZero, err := json.Marshal(ToolMeta{V: 1, OK: false, Code: "failed"})
	if err != nil {
		t.Fatalf("json.Marshal(ToolMeta) error = %v", err)
	}
	wantZero := `{"v":1,"ok":false,"code":"failed"}`
	if string(rawZero) != wantZero {
		t.Fatalf("ToolMeta zero JSON = %s, want %s", rawZero, wantZero)
	}
}

func TestRenderInvalidHeadValueReturnsError(t *testing.T) {
	if _, err := Render(Result{
		Head: []Information{{Key: "bad", Value: func() {}}},
	}); err == nil {
		t.Fatalf("expected error for unmarshalable Head value, got nil")
	}
}

func TestAppendNotes(t *testing.T) {
	cases := []struct {
		name  string
		body  string
		notes []string
		want  string
	}{
		{name: "no_notes", body: "hello", notes: nil, want: "hello"},
		{name: "empty_notes_ignored", body: "hello", notes: []string{"", ""}, want: "hello"},
		{name: "empty_body_single_note", body: "", notes: []string{"note"}, want: "note"},
		{name: "empty_body_multiple_notes", body: "", notes: []string{"a", "", "b"}, want: "a\n\nb"},
		{name: "body_no_trailing_nl", body: "hello", notes: []string{"n1", "n2"}, want: "hello\n\nn1\n\nn2"},
		{name: "body_with_trailing_nl", body: "hello\n", notes: []string{"n1"}, want: "hello\n\nn1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AppendNotes(tc.body, tc.notes...)
			if got != tc.want {
				t.Fatalf("AppendNotes(%q, %v) = %q, want %q", tc.body, tc.notes, got, tc.want)
			}
			rendered, err := Render(Result{Body: tc.body, Notes: tc.notes})
			if err != nil {
				t.Fatalf("Render() error = %v", err)
			}
			if "{}\n"+got != rendered && !(got == "" && rendered == "{}\n") {
				t.Fatalf("AppendNotes = %q vs Render = %q", got, rendered)
			}
		})
	}
}
