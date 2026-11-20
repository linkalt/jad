package anthropicadapter

import (
	"strings"
	"testing"

	"jad/backend-go/internal/promptcache"
)

const cacheBody = `{"model":"m","instructions":"rules","input":[
  {"role":"developer","content":"system prompt"},
  {"role":"user","content":"first"},
  {"role":"assistant","content":[{"type":"output_text","text":"answer"}]},
  {"role":"user","content":"second"},
  {"role":"developer","content":"changing state context"}],
 "tools":[{"type":"function","name":"a","parameters":{}},{"type":"function","name":"b","parameters":{}}]}`

func markedPaths(t *testing.T, request anthropicRequest) []string {
	t.Helper()
	var paths []string
	if request.CacheControl != nil {
		paths = append(paths, "top")
	}
	for i, tool := range request.Tools {
		if tool.CacheControl != nil {
			paths = append(paths, "tool"+itoa(i))
		}
	}
	for i, block := range request.System {
		if block.CacheControl != nil {
			paths = append(paths, "system"+itoa(i))
		}
	}
	for m, message := range request.Messages {
		for b, block := range message.Content {
			if block.CacheControl != nil {
				paths = append(paths, "msg"+itoa(m)+"."+itoa(b))
			}
		}
	}
	return paths
}

// Without a cache plan the adapter places no breakpoint: caching is the cache manager's.
func TestNoPlanMarksNothing(t *testing.T) {
	request := translateOK(t, mustConfig(t, `{}`), cacheBody)
	if paths := markedPaths(t, request); len(paths) != 0 {
		t.Fatalf("no plan must place no breakpoint, got %v", paths)
	}
	if strings.Contains(asJSON(t, request), "cache_control") {
		t.Fatal("no cache_control may be sent without a plan")
	}
}

// A state block now sits inside the history, after the item it follows. An anchor at the
// end of the history must stay on real conversation text, never on the block, and the block
// must not merge into a neighbouring message's cacheable blocks.
const cacheBodyMidBlock = `{"model":"m","instructions":"rules","input":[
  {"role":"developer","content":"system prompt"},
  {"role":"user","content":"first"},
  {"role":"assistant","content":[{"type":"output_text","text":"answer"}]},
  {"role":"developer","content":"state block in the middle"},
  {"role":"user","content":"second"}],
 "tools":[{"type":"function","name":"a","parameters":{}}]}`

func TestHistoryBreakpointSkipsAStateBlockInTheMiddleOfTheHistory(t *testing.T) {
	for name, config := range map[string]string{
		"mid_conversation_system off": `{}`,
		"mid_conversation_system on":  `{"default_profile":{"mid_conversation_system":true}}`,
	} {
		// input[4] is the last history item, "second".
		request := translatePlan(t, mustConfig(t, config), cacheBodyMidBlock, advanced(anchor(promptcache.SlotLastStep, 4, "5m")))
		var marked *anthropicBlock
		for m := range request.Messages {
			for b := range request.Messages[m].Content {
				if block := &request.Messages[m].Content[b]; block.CacheControl != nil {
					if marked != nil {
						t.Fatalf("%s: more than one history breakpoint: %s", name, asJSON(t, request))
					}
					marked = block
				}
			}
		}
		if marked == nil || marked.Text != "second" || marked.folded {
			t.Errorf("%s: breakpoint on %+v, want the last real user text \"second\"\n%s", name, marked, asJSON(t, request))
		}
	}
}
