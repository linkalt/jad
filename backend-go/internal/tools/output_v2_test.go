package tools

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

var contentTokenPattern = regexp.MustCompile(`token=r_[A-Za-z0-9_-]+`)

func maskContentTokens(s string) string {
	return contentTokenPattern.ReplaceAllString(s, "token=r_MASKED")
}

func TestRenderV1ByteIdentity(t *testing.T) {
	t.Run("without content", func(t *testing.T) {
		opts := ResultOptions{
			ID:      "caller-id",
			Status:  StatusOK,
			Summary: "done",
			Information: []Information{
				{Key: "k1", Value: "v1"},
				{Key: "k2", Value: 42},
			},
		}
		wantOpts := opts
		wantOpts.ID = "call-1"
		want, err := RenderToolResult(wantOpts)
		if err != nil {
			t.Fatalf("RenderToolResult() error = %v", err)
		}

		got, err := Render(ResultFormatV1, "call-1", Result{V1: &opts})
		if err != nil {
			t.Fatalf("Render(v1) error = %v", err)
		}
		if got != want {
			t.Fatalf("Render(v1) =\n%q\nwant:\n%q", got, want)
		}
		if opts.ID != "caller-id" {
			t.Fatalf("Render mutated caller V1.ID to %q", opts.ID)
		}

		// The empty format follows DefaultResultFormat, which is v2.
		wantDefault, err := Render(ResultFormatV2, "call-1", Result{V1: &opts})
		if err != nil {
			t.Fatalf("Render(v2) error = %v", err)
		}
		gotDefault, err := Render("", "call-1", Result{V1: &opts})
		if err != nil {
			t.Fatalf("Render(\"\") error = %v", err)
		}
		if gotDefault != wantDefault {
			t.Fatalf("Render(\"\") =\n%q\nwant:\n%q", gotDefault, wantDefault)
		}
	})

	t.Run("with content and extra content", func(t *testing.T) {
		opts := ResultOptions{
			Status:  StatusOK,
			Summary: "read file",
			Information: []Information{
				{Key: "path", Value: "a/b.go"},
			},
			Content: &Content{Text: "line1\nline2", Encoding: "utf8"},
		}
		wantOpts := opts
		wantOpts.ID = "call-2"
		want, err := RenderToolResult(wantOpts)
		if err != nil {
			t.Fatalf("RenderToolResult() error = %v", err)
		}
		extra1 := Content{Text: "hook ok"}
		extra2 := Content{Text: "AQID", Encoding: "base64"}
		want, err = AppendContent(want, extra1)
		if err != nil {
			t.Fatalf("AppendContent(1) error = %v", err)
		}
		want, err = AppendContent(want, extra2)
		if err != nil {
			t.Fatalf("AppendContent(2) error = %v", err)
		}

		got, err := Render(ResultFormatV1, "call-2", Result{
			V1:             &opts,
			V1ExtraContent: []Content{extra1, extra2},
			Notes:          []string{"ignored-in-v1"},
		})
		if err != nil {
			t.Fatalf("Render(v1) error = %v", err)
		}
		if maskContentTokens(got) != maskContentTokens(want) {
			t.Fatalf("masked Render(v1) =\n%s\nwant:\n%s", maskContentTokens(got), maskContentTokens(want))
		}
		if strings.Contains(got, "ignored-in-v1") {
			t.Fatalf("Render(v1) unexpectedly included Notes: %q", got)
		}
	})

	t.Run("prerendered with extra content", func(t *testing.T) {
		base := "raw legacy text\n"
		extra := Content{Text: "scan note"}
		want, err := AppendContent(base, extra)
		if err != nil {
			t.Fatalf("AppendContent() error = %v", err)
		}
		got, err := Render(ResultFormatV1, "call-3", Result{
			PreRendered:    true,
			Body:           base,
			V1ExtraContent: []Content{extra},
			Notes:          []string{"ignored-in-v1"},
		})
		if err != nil {
			t.Fatalf("Render(v1 PreRendered) error = %v", err)
		}
		if maskContentTokens(got) != maskContentTokens(want) {
			t.Fatalf("masked Render(v1 PreRendered) =\n%s\nwant:\n%s", maskContentTokens(got), maskContentTokens(want))
		}
		if strings.Contains(got, "ignored-in-v1") {
			t.Fatalf("Render(v1 PreRendered) unexpectedly included Notes: %q", got)
		}
	})
}

func TestRenderV1Synthesized(t *testing.T) {
	t.Run("success without msg or body", func(t *testing.T) {
		want, err := RenderToolResult(ResultOptions{
			ID:     "c1",
			Status: StatusOK,
			Information: []Information{
				{Key: "first", Value: "a"},
				{Key: "second", Value: 2},
			},
		})
		if err != nil {
			t.Fatalf("RenderToolResult() error = %v", err)
		}
		got, err := Render(ResultFormatV1, "c1", Result{
			Head: []Information{
				{Key: "first", Value: "a"},
				{Key: "second", Value: 2},
			},
			Notes: []string{"ignored-note"},
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if got != want {
			t.Fatalf("Render() =\n%q\nwant:\n%q", got, want)
		}
	})

	t.Run("error with meta status override and msg fallback", func(t *testing.T) {
		want, err := RenderToolResult(ResultOptions{
			ID:      "c2",
			Status:  StatusNotFound,
			Summary: "missing_item",
			Information: []Information{
				{Key: "error_type", Value: "execution"},
				{Key: "error_code", Value: "missing_item"},
				{Key: "id", Value: "x1"},
			},
			Content: &Content{Text: "body-text"},
		})
		if err != nil {
			t.Fatalf("RenderToolResult() error = %v", err)
		}
		got, err := Render(ResultFormatV1, "c2", Result{
			Error: "missing_item",
			Retry: true,
			Fix:   map[string]any{"id": "x2"},
			Head:  []Information{{Key: "id", Value: "x1"}},
			Body:  "body-text",
			Meta:  ToolMeta{V: 1, OK: false, Code: "missing_item", Status: StatusNotFound},
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if maskContentTokens(got) != maskContentTokens(want) {
			t.Fatalf("masked Render() =\n%s\nwant:\n%s", maskContentTokens(got), maskContentTokens(want))
		}
	})

	t.Run("error with msg uses msg as summary", func(t *testing.T) {
		want, err := RenderToolResult(ResultOptions{
			ID:      "c3",
			Status:  StatusError,
			Summary: "item not found",
			Information: []Information{
				{Key: "error_type", Value: "execution"},
				{Key: "error_code", Value: "not_found"},
			},
		})
		if err != nil {
			t.Fatalf("RenderToolResult() error = %v", err)
		}
		got, err := Render(ResultFormatV1, "c3", Result{
			Error: "not_found",
			Msg:   "item not found",
		})
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		if got != want {
			t.Fatalf("Render() =\n%q\nwant:\n%q", got, want)
		}
	})
}

func TestRenderV2IgnoresMetaAndV1(t *testing.T) {
	exit := 7
	got, err := Render(ResultFormatV2, "SENTINEL_CALL_ID", Result{
		Meta: ToolMeta{
			V:        1,
			OK:       false,
			Code:     "SENTINEL_META_CODE",
			Status:   StatusForbidden,
			ExitCode: &exit,
			Signal:   "SENTINEL_SIG",
			State:    "SENTINEL_STATE",
		},
		V1: &ResultOptions{
			ID:          "SENTINEL_V1_ID",
			Status:      StatusError,
			Summary:     "SENTINEL_V1_SUMMARY",
			Information: []Information{{Key: "SENTINEL_V1_KEY", Value: "SENTINEL_V1_VAL"}},
			Content:     &Content{Text: "SENTINEL_V1_CONTENT"},
		},
		V1ExtraContent: []Content{{Text: "SENTINEL_V1_EXTRA"}},
	})
	if err != nil {
		t.Fatalf("Render(v2) error = %v", err)
	}
	if got != "{}\n" {
		t.Fatalf("Render(v2) = %q, want %q", got, "{}\\n")
	}
	if strings.Contains(got, "SENTINEL") {
		t.Fatalf("Render(v2) leaked sentinel value: %q", got)
	}
}

func TestRenderV2HeadOrderingAndGating(t *testing.T) {
	t.Run("full canonical order", func(t *testing.T) {
		got, err := Render(ResultFormatV2, "call-1", Result{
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
			t.Fatalf("Render(v2) error = %v", err)
		}
		want := `{"error":"bad_input","msg":"use one of the allowed verbs","retry":true,"fix":{"allowed":["get","list"]},"next":{"cursor":"c2"},"cut":true,"run":"bg-1","exit":1,"signal":"TERM","pending":2,"user":"hi","ignored":["foo"],"custom_first":"a","custom_second":99,"enc":"base64"}` + "\nAQID"
		if got != want {
			t.Fatalf("Render(v2) =\n%s\nwant:\n%s", got, want)
		}
	})

	t.Run("msg retry fix gated on error", func(t *testing.T) {
		got, err := Render(ResultFormatV2, "call-1", Result{
			Msg:   "should not emit",
			Retry: true,
			Fix:   map[string]any{"a": 1},
			Enc:   "utf8",
			Body:  "ok",
		})
		if err != nil {
			t.Fatalf("Render(v2) error = %v", err)
		}
		want := "{}\nok"
		if got != want {
			t.Fatalf("Render(v2) = %q, want %q", got, want)
		}
	})
}

func TestRenderV2HeadCollisions(t *testing.T) {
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
			if _, err := Render(ResultFormatV2, "call-1", tc.res); err == nil {
				t.Fatalf("Render(v2) expected collision error for %s, got nil", tc.name)
			}
		})
	}
}

func TestRenderV2HeadZeroOmission(t *testing.T) {
	var nilIntPtr *int
	zeroInt := 0
	emptyStr := ""

	got, err := Render(ResultFormatV2, "call-1", Result{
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
		t.Fatalf("Render(v2) error = %v", err)
	}
	want := `{"exit":0,"ptr_empty_str":"","nonzero_json_num":42}` + "\n"
	if got != want {
		t.Fatalf("Render(v2) = %q, want %q", got, want)
	}
}

func TestRenderV2FramingAndPreRendered(t *testing.T) {
	t.Run("empty result", func(t *testing.T) {
		got, err := Render(ResultFormatV2, "call-1", Result{})
		if err != nil {
			t.Fatalf("Render(v2) error = %v", err)
		}
		if got != "{}\n" {
			t.Fatalf("got %q, want %q", got, "{}\\n")
		}
	})

	t.Run("body without trailing newline stays without trailing newline", func(t *testing.T) {
		got, err := Render(ResultFormatV2, "call-1", Result{Body: "alpha\nbeta"})
		if err != nil {
			t.Fatalf("Render(v2) error = %v", err)
		}
		if got != "{}\nalpha\nbeta" {
			t.Fatalf("got %q, want %q", got, "{}\\nalpha\\nbeta")
		}
	})

	t.Run("body with trailing newline keeps trailing newline", func(t *testing.T) {
		got, err := Render(ResultFormatV2, "call-1", Result{Body: "alpha\n"})
		if err != nil {
			t.Fatalf("Render(v2) error = %v", err)
		}
		if got != "{}\nalpha\n" {
			t.Fatalf("got %q, want %q", got, "{}\\nalpha\\n")
		}
	})

	t.Run("prerendered passes body through and joins notes", func(t *testing.T) {
		got, err := Render(ResultFormatV2, "call-1", Result{
			PreRendered: true,
			Body:        `{"ok":true}` + "\ninner",
			Notes:       []string{"hook note"},
		})
		if err != nil {
			t.Fatalf("Render(v2 PreRendered) error = %v", err)
		}
		want := `{"ok":true}` + "\ninner\n\nhook note"
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}

		gotNoNotes, err := Render(ResultFormatV2, "call-1", Result{
			PreRendered: true,
			Body:        "{}\n",
		})
		if err != nil {
			t.Fatalf("Render(v2 PreRendered no notes) error = %v", err)
		}
		if gotNoNotes != "{}\n" {
			t.Fatalf("got %q, want %q", gotNoNotes, "{}\\n")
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

	got, err := Render(ResultFormatV2, "call-1", Result{Body: "line\n", Notes: []string{"n1", "n2"}})
	if err != nil {
		t.Fatalf("Render(v2) error = %v", err)
	}
	if got != "{}\nline\n\nn1\n\nn2" {
		t.Fatalf("Render(v2) = %q, want %q", got, "{}\\nline\\n\\nn1\\n\\nn2")
	}
}

func TestRenderV2Escaping(t *testing.T) {
	got, err := Render(ResultFormatV2, "call-1", Result{
		Error: "bad",
		Msg:   "a<b&c>d\ne\u2028f\u2029g",
		Head: []Information{
			{Key: "note", Value: "1<2&3>4\nline2\u2028sep"},
		},
	})
	if err != nil {
		t.Fatalf("Render(v2) error = %v", err)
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

func TestRenderFormatHandling(t *testing.T) {
	if _, err := Render(ResultFormat("v3"), "call-1", Result{}); err == nil {
		t.Fatalf("expected error for unknown ResultFormat")
	}
	if DefaultResultFormat != ResultFormatV2 {
		t.Fatalf("DefaultResultFormat = %q, want %q", DefaultResultFormat, ResultFormatV2)
	}
	res := Result{Error: "not_found", Msg: "missing"}
	got, err := Render("", "call-1", res)
	if err != nil {
		t.Fatalf("Render(\"\") error = %v", err)
	}
	if want := "{\"error\":\"not_found\",\"msg\":\"missing\"}\n"; got != want {
		t.Fatalf("Render(\"\") = %q, want the v2 head %q", got, want)
	}
	gotV1, err := Render(ResultFormatV1, "call-1", res)
	if err != nil {
		t.Fatalf("Render(v1) error = %v", err)
	}
	if !strings.Contains(gotV1, "--- INFORMATION ---") {
		t.Fatalf("Render(v1) did not render v1 envelope: %q", gotV1)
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
	v2, err := Render(ResultFormatV2, "c1", res)
	if err != nil {
		t.Fatalf("Render(v2) error = %v", err)
	}
	if v2 != `{"error":"path_outside_workspace","msg":"outside root","path":"../secret"}`+"\n" {
		t.Fatalf("Render(v2) = %q", v2)
	}

	res.Meta.Status = StatusForbidden
	v1, err := Render(ResultFormatV1, "c1", res)
	if err != nil {
		t.Fatalf("Render(v1) error = %v", err)
	}
	if !strings.Contains(v1, `"status":"forbidden"`) || !strings.Contains(v1, "error_code: path_outside_workspace") {
		t.Fatalf("Render(v1) = %q", v1)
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

func TestRenderV2InvalidHeadValueReturnsError(t *testing.T) {
	if _, err := Render(ResultFormatV2, "call-1", Result{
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
			v2, err := Render(ResultFormatV2, "c1", Result{PreRendered: true, Body: tc.body, Notes: tc.notes})
			if err != nil {
				t.Fatalf("Render(V2) error = %v", err)
			}
			if got != v2 {
				t.Fatalf("AppendNotes = %q != Render(V2) = %q", got, v2)
			}
		})
	}
}
