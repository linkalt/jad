package native

import (
	"strings"
	"testing"
)

// staleIDs are the ids of the entries a result marks stale, in order.
func staleIDs(got string) string {
	var ids []string
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "#") && strings.Contains(line, " [stale: ") {
			ids = append(ids, line[:strings.Index(line, " ")])
		}
	}
	return strings.Join(ids, " ")
}

// The headers name the stale entries, so the caller needs no list to find them.
func TestCodeContextStaleIDsInHeaders(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	original := numbered("a", 20)
	f.write("a.go", original)
	f.write("b.go", numbered("b", 10))
	f.call(`{"action":"read","task":"T-50","items":[
		{"path":"a.go","start":2,"end":3,"description":"one"},{"path":"a.go","start":5,"end":6,"description":"two"},
		{"path":"a.go","start":8,"end":9,"description":"three"},{"path":"b.go","start":1,"end":2,"description":"four"}]}`)
	edited := strings.NewReplacer("a2\n", "a2 edited\n", "a5\n", "a5 edited\n").Replace(original)
	f.write("a.go", edited)
	f.write("b.go", strings.Replace(numbered("b", 10), "b1\n", "b1 edited\n", 1))

	// get and list mark each stale entry with its id, so the caller needs no other list.
	if got := f.call(`{"action":"get","task":"T-50"}`); staleIDs(got) != "#1 #2 #4" || codeBlock(t, got, "a.go") != "a8\na9\n" {
		t.Fatalf("get without the stale ids:\n%s", got)
	}
	if got := f.call(`{"action":"list","task":"T-50"}`); staleIDs(got) != "#1 #2 #4" {
		t.Fatalf("list without the stale ids:\n%s", got)
	}

	// read reports the stale entries of the file it read, never those of another file.
	if got := f.call(`{"action":"read","task":"T-50","items":[{"path":"a.go","start":15,"end":16,"description":"five"}]}`); !strings.HasPrefix(got, "{\"gen\":2}\nsaved: #5; stale #1-2\n") {
		t.Fatalf("read of a.go did not name its stale entries:\n%s", got)
	}
	// update refreshes #1, so only #2 is left in a.go; a batch over both files names #4 too.
	if got := f.call(`{"action":"update","task":"T-50","items":[{"id":1},{"id":4,"description":"four, read again","start":3,"end":4}]}`); !strings.HasPrefix(got, "{\"gen\":3}\nstale #2\nsaved: #1 #4\n") {
		t.Fatalf("update did not name the entries still stale:\n%s", got)
	}
	f.write("b.go", strings.Replace(numbered("b", 10), "b3\n", "b3 edited\n", 1))
	if got := f.call(`{"action":"read","task":"T-50","items":[{"path":"a.go","start":11,"end":11},{"path":"b.go","start":9,"end":9}]}`); !strings.Contains(got, "\nstale #2, #4\n") {
		t.Fatalf("a read of two files did not name the stale entries of both:\n%s", got)
	}

	// Code that only moved is not stale; nothing is reported.
	f.write("c.go", numbered("c", 6))
	f.call(`{"action":"read","task":"T-51","items":[{"path":"c.go","start":2,"end":3,"description":"moves"}]}`)
	f.write("c.go", "top\n"+numbered("c", 6))
	if got := f.call(`{"action":"read","task":"T-51","items":[{"path":"c.go","start":6,"end":6}]}`); strings.Contains(got, "stale") {
		t.Fatalf("a moved entry was reported stale:\n%s", got)
	}
}
