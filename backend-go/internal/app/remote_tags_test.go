package app

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/remoteapi"
)

// A remote sub-agent run carries the tags the target resolved: canonical on a fresh start, the
// source's on a resume that names none, replaced or cleared on a resume that names a list.
func TestRemoteSubagentTagsAreResolvedByTheTarget(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Finds facts."})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	start := func(requestID, resume string, tags any) (int, map[string]any) {
		body := map[string]any{"session": "demo", "profile": "dev/coder", "agent": "explore", "task": "find the answer", "request_id": requestID}
		if resume != "" {
			body["resume"] = resume
		}
		if tags != nil {
			body["tags"] = tags
		}
		return server.call(t, "POST", remoteapi.Prefix+"/subagents", remoteTestSecret, body)
	}
	tagsOf := func(view map[string]any) any { return view["tags"] }

	status, body := start("req-tags-fresh", "", []string{" Alpha", "beta ", "alpha"})
	if status != 202 || !reflect.DeepEqual(tagsOf(body), []any{"alpha", "beta"}) {
		t.Fatalf("fresh start: %d %v", status, body)
	}
	source := body["id"].(string)
	if done := server.waitDone(t, source); done["state"] != "done" || !reflect.DeepEqual(tagsOf(done), []any{"alpha", "beta"}) {
		t.Fatalf("fresh run ended: %v", done)
	}

	status, body = start("req-tags-plain", "", nil)
	if _, present := body["tags"]; status != 202 || present {
		t.Fatalf("untagged start: %d %v", status, body)
	}
	if done := server.waitDone(t, body["id"].(string)); done["tags"] != nil {
		t.Fatalf("untagged run ended with tags: %v", done)
	}

	for _, c := range []struct {
		name string
		tags any
		want any
	}{
		{"inherit", nil, []any{"alpha", "beta"}},
		{"replace", []string{"New"}, []any{"new"}},
		{"clear", []string{}, nil},
	} {
		status, body = start("req-tags-"+c.name, source, c.tags)
		if status != 202 {
			t.Fatalf("%s: %d %v", c.name, status, body)
		}
		if done := server.waitDone(t, body["id"].(string)); done["state"] != "done" || !reflect.DeepEqual(tagsOf(done), c.want) {
			t.Fatalf("%s: resumed run %v, want tags %v", c.name, done, c.want)
		}
	}

	tooMany := make([]string, 33)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("t%d", i)
	}
	for name, tags := range map[string][]string{"too many": tooMany, "too long": {strings.Repeat("x", 51)}, "blank": {"   ", "\t"}} {
		status, body = start("req-tags-bad-"+strings.ReplaceAll(name, " ", "-"), "", tags)
		if name == "blank" {
			// Blank items are dropped by the canonical form, which leaves an empty list.
			if status != 202 || body["tags"] != nil {
				t.Fatalf("%s: %d %v", name, status, body)
			}
			server.waitDone(t, body["id"].(string))
			continue
		}
		if status != 409 || body["code"] != "invalid_tags" {
			t.Fatalf("%s: %d %v, want invalid_tags", name, status, body)
		}
	}
}
