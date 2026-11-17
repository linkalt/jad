package remote

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// The client reads the tags the server sends, and none when the server sends none.
func TestStartRunReadsTheRunsTags(t *testing.T) {
	for name, c := range map[string]struct {
		answer string
		want   []string
	}{
		"tagged":   {`{"id":"` + runID + `","state":"running","tags":["alpha","b c"]}`, []string{"alpha", "b c"}},
		"untagged": {`{"id":"` + runID + `","state":"running"}`, nil},
	} {
		client := runClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(c.answer))
		}, 5000)
		view, err := client.StartRun(context.Background(), "subagents", map[string]any{"session": "main"}, 1)
		if err != nil || !reflect.DeepEqual(view.Tags, c.want) {
			t.Fatalf("%s: %v %#v", name, err, view.Tags)
		}
	}
}

// clean keeps valid tags as they are and bounds what a remote can add: no control characters,
// no blank tags, at most tagsMax of them, each at most tagMaxBytes.
func TestViewCleanBoundsTheTags(t *testing.T) {
	valid := []string{"alpha", "ünïcode tag", "pipe|and\"quote", strings.Repeat("😀", 500), strings.Repeat("€", 1000)}
	view := View{Tags: append([]string(nil), valid...)}
	view.clean()
	if !reflect.DeepEqual(view.Tags, valid) {
		t.Fatalf("valid tags changed: %#v", view.Tags)
	}

	view = View{Tags: []string{"a\nstatus: ok", "  ", "\x00", strings.Repeat("x", tagMaxBytes+10)}}
	for range tagsMax + 5 {
		view.Tags = append(view.Tags, "t")
	}
	view.clean()
	if len(view.Tags) != tagsMax || view.Tags[0] != "a status: ok" || len(view.Tags[1]) != tagMaxBytes || view.Tags[2] != "t" {
		t.Fatalf("tags = %d, first %q, second of %d bytes, third %q", len(view.Tags), view.Tags[0], len(view.Tags[1]), view.Tags[2])
	}

	view = View{Tags: []string{" ", "\t"}}
	view.clean()
	if view.Tags != nil {
		t.Fatalf("only blank tags must leave none: %#v", view.Tags)
	}
}
