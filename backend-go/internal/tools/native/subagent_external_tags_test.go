package native

import (
	"reflect"
	"testing"
)

// ExternalRun.Tags hands out a copy of the run's tags, and nil for an untagged run.
func TestExternalRunTagsAreACopy(t *testing.T) {
	run := &subagentRun{tags: []string{"alpha", "beta"}}
	external := &ExternalRun{run: run}
	tags := external.Tags()
	if !reflect.DeepEqual(tags, []string{"alpha", "beta"}) {
		t.Fatalf("tags = %#v", tags)
	}
	tags[0] = "changed"
	if run.tags[0] != "alpha" || external.Tags()[0] != "alpha" {
		t.Fatalf("the run's tags changed through a copy: %#v", run.tags)
	}
	if got := (&ExternalRun{run: &subagentRun{}}).Tags(); got != nil {
		t.Fatalf("untagged run: %#v", got)
	}
}
