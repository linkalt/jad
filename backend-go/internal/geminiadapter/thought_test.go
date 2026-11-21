package geminiadapter

import (
	"reflect"
	"strings"
	"testing"
)

func TestThoughtsRoundTrip(t *testing.T) {
	thoughts := []Thought{
		{Signature: "sig-1", Summary: []Content{{Type: "text", Text: "first"}, {Type: "text", Text: "second"}}},
		{Summary: []Content{{Type: "text", Text: "unsigned"}}},
		{Signature: "sig-3"},
	}
	encoded := EncodeThoughts(thoughts)
	if !strings.HasPrefix(encoded, ThoughtTag) {
		t.Fatalf("encoded = %q", encoded)
	}
	got, ok := DecodeThoughts(encoded)
	if !ok || !reflect.DeepEqual(got, thoughts) {
		t.Errorf("got %+v ok=%v, want %+v", got, ok, thoughts)
	}
}

func TestEncodeThoughtsNeedsASignature(t *testing.T) {
	if got := EncodeThoughts(nil); got != "" {
		t.Errorf("nil: %q", got)
	}
	if got := EncodeThoughts([]Thought{{Summary: []Content{{Type: "text", Text: "x"}}}, {}}); got != "" {
		t.Errorf("unsigned: %q", got)
	}
}

func TestEncodeThoughtsKeepsOnlyText(t *testing.T) {
	encoded := EncodeThoughts([]Thought{{Signature: "s", Summary: []Content{
		{Type: "text", Text: "keep"}, {Type: "text"}, {Type: "image", Data: "AAAA", MimeType: "image/png"}}}})
	got, ok := DecodeThoughts(encoded)
	if !ok || !reflect.DeepEqual(got, []Thought{{Signature: "s", Summary: []Content{{Type: "text", Text: "keep"}}}}) {
		t.Errorf("got %+v ok=%v", got, ok)
	}
}

func TestDecodeThoughtsRefusesWhatIsNotOurs(t *testing.T) {
	for name, value := range map[string]string{
		"empty":                 ``,
		"no tag":                `{"thoughts":[{"signature":"s"}]}`,
		"anthropic blocks":      `[{"type":"thinking","thinking":"t","signature":"s"}]`,
		"other tag":             `gemini-interactions.thoughts.v2:{"thoughts":[{"signature":"s"}]}`,
		"tag only":              ThoughtTag,
		"no thoughts":           ThoughtTag + `{"thoughts":[]}`,
		"null":                  ThoughtTag + `null`,
		"unknown field":         ThoughtTag + `{"thoughts":[{"signature":"s"}],"extra":1}`,
		"unknown thought field": ThoughtTag + `{"thoughts":[{"signature":"s","text":"x"}]}`,
		"mistyped":              ThoughtTag + `{"thoughts":[{"signature":5}]}`,
		"image summary":         ThoughtTag + `{"thoughts":[{"signature":"s","summary":[{"type":"image","data":"AAAA"}]}]}`,
		"empty text":            ThoughtTag + `{"thoughts":[{"signature":"s","summary":[{"type":"text"}]}]}`,
		"text with data":        ThoughtTag + `{"thoughts":[{"signature":"s","summary":[{"type":"text","text":"x","data":"y"}]}]}`,
		"trailing data":         ThoughtTag + `{"thoughts":[{"signature":"s"}]} {}`,
		"trailing brace":        ThoughtTag + `{"thoughts":[{"signature":"s"}]}}`,
		"truncated":             ThoughtTag + `{"thoughts":[{"signature":"s"`,
	} {
		if got, ok := DecodeThoughts(value); ok || got != nil {
			t.Errorf("%s: got %+v ok=%v", name, got, ok)
		}
	}
}
