package native

import (
	"strings"
	"testing"
)

func TestCodeContextIDRanges(t *testing.T) {
	f := newCodeContextFixture(t, nil)
	f.write("r.go", numbered("r", 20))
	f.call(`{"action":"read","task":"T-40","items":[
		{"start":1,"end":1,"description":"one","path":"r.go"},
		{"start":3,"end":3,"description":"two","path":"r.go"},
		{"start":5,"end":5,"description":"three","path":"r.go"},
		{"start":7,"end":7,"description":"four","path":"r.go"},
		{"start":9,"end":9,"description":"five","path":"r.go"}]}`)
	f.call(`{"action":"drop","task":"T-40","ids":[2]}`)
	shown := func(got string) []string {
		var descriptions []string
		for _, line := range strings.Split(got, "\n") {
			if strings.HasPrefix(line, "#") {
				descriptions = append(descriptions, line[strings.LastIndex(line, "  ")+2:])
			}
		}
		return descriptions
	}
	for arguments, want := range map[string]string{
		// A range skips the ids no entry has; the gap of a dropped entry is not reported.
		`{"action":"get","task":"T-40","ids":["1-4"]}`: "one three four",
		// Ranges and ids mix, and spaces are allowed.
		`{"action":"get","task":"T-40","ids":[5," 1 - 1 "]}`: "one five",
		// A range alone, as ids or as id.
		`{"action":"get","task":"T-40","ids":"4-5"}`: "four five",
		`{"action":"get","task":"T-40","id":"3-9"}`:  "three four five",
	} {
		got := f.call(arguments)
		if descriptions := strings.Join(shown(got), " "); descriptions != want || strings.Contains(got, "no entry") {
			t.Fatalf("%s showed %q, want %q:\n%s", arguments, descriptions, want, got)
		}
	}
	// A range given twice is reported once.
	if got := f.call(`{"action":"get","task":"T-40","ids":["10-20",2,1,"10-20"]}`); !strings.HasPrefix(got, "{\"gen\":2}\nno entry 2, 10-20\n") || len(shown(got)) != 1 {
		t.Fatalf("ids and ranges naming no entry were not reported:\n%s", got)
	}
	if got := f.call(`{"action":"drop","task":"T-40","ids":["3-4","7-9"]}`); got != ccV2(3, "no entry 7-9\n") {
		t.Fatalf("drop of id ranges:\n%s", got)
	}
	if got := f.call(`{"action":"get","task":"T-40","ids":["1-9"]}`); strings.Join(shown(got), " ") != "one five" {
		t.Fatalf("the dropped ids 3 and 4 are still there:\n%s", got)
	}
	for arguments, want := range map[string]string{
		`{"action":"get","task":"T-40","ids":["5-2"]}`: "invalid_range",
		`{"action":"get","task":"T-40","ids":["0-3"]}`: "validation_failed",
		`{"action":"get","task":"T-40","ids":["a-b"]}`: "validation_failed",
		// An id too large for an entry is refused, never read as get without ids (all).
		`{"action":"get","task":"T-40","ids":["99999999999999999999"]}`: "invalid_id",
		`{"action":"get","task":"T-40","ids":[99999999999999999999]}`:   "invalid_id",
		`{"action":"get","task":"T-40","ids":[9007199254740993]}`:       "invalid_id",
		`{"action":"drop","task":"T-40","ids":[99999999999999999999]}`:  "invalid_id",
	} {
		if got := f.call(arguments); ccCode(t, got) != want {
			t.Fatalf("%s answered, want %s:\n%s", arguments, want, got)
		}
	}
	// A range whose end is too large for an entry names the id it refuses.
	got := f.call(`{"action":"get","task":"T-40","ids":["99999999999999999999-1"]}`)
	if code, msg := v2Error(t, got); code != "invalid_id" || !strings.Contains(msg, "ids holds 99999999999999999999-1, which is not an entry id") {
		t.Fatalf("a range past the largest id answered:\n%s", got)
	}
}
