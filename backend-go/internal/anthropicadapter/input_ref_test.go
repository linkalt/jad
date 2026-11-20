package anthropicadapter

import (
	"strconv"
	"strings"
	"testing"
)

// refLayout renders where every block came from: "system:text0,text1" then one
// "role:type<ref>,..." entry per message, joined by "|". A ref of 0 means the block
// did not come from input[].
func refLayout(request anthropicRequest) string {
	render := func(blocks []anthropicBlock) string {
		parts := make([]string, len(blocks))
		for index, block := range blocks {
			parts[index] = block.Type + strconv.Itoa(block.inputRef)
		}
		return strings.Join(parts, ",")
	}
	entries := []string{"system:" + render(request.System)}
	for _, message := range request.Messages {
		entries = append(entries, message.Role+":"+render(message.Content))
	}
	return strings.Join(entries, "|")
}

func checkRefLayout(t *testing.T, config *Config, body, want string) {
	t.Helper()
	if got := refLayout(translateOK(t, config, body)); got != want {
		t.Errorf("input refs\n got  %s\n want %s\nbody %s", got, want, body)
	}
}

func TestInputRefOfInstructionsAndBareStringInput(t *testing.T) {
	checkRefLayout(t, mustConfig(t, `{}`), `{"model":"m","instructions":"rules","input":"hello"}`,
		"system:text0|user:text1")
}

func TestInputRefOfSystemPrefixIsZero(t *testing.T) {
	config := mustConfig(t, `{"upstream":{"system_prefix":"prefix"}}`)
	checkRefLayout(t, config, `{"model":"m","instructions":"rules","input":[{"role":"developer","content":"dev"},{"role":"user","content":"hi"}]}`,
		"system:text0,text0,text1|user:text2")
}

// Every input[] item kind, in one conversation: leading developer text (system), user and
// assistant messages, calls, a matched result, a folded developer message that forces the
// unanswered call to be synthesized, an orphan result and a reasoning item.
func TestInputRefOfEveryItemKind(t *testing.T) {
	body := `{"model":"m","input":[
	  {"role":"developer","content":"lead"},
	  {"role":"user","content":"u"},
	  {"role":"assistant","content":[{"type":"output_text","text":"a"}]},
	  {"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
	  {"type":"function_call","call_id":"c2","name":"f","arguments":"{}"},
	  {"type":"function_call_output","call_id":"c2","output":"done"},
	  {"role":"developer","content":"ctx"},
	  {"type":"function_call_output","call_id":"zzz","output":"late"},
	  {"type":"reasoning","id":"rs","summary":[],"encrypted_content":"[{\"type\":\"thinking\",\"thinking\":\"t\",\"signature\":\"S\"}]"}]}`
	checkRefLayout(t, mustConfig(t, `{}`), body,
		// system: input[0]. user: input[1]. assistant: text input[2], tool_use input[3], input[4].
		// user: the matched result of input[5] (a tool_result keeps its own ref), the synthesized
		// result of c1 (input[3]'s ref 4), the folded developer text (input[6]), then the orphan
		// result's two blocks (input[7]). assistant: the thinking block of input[8].
		"system:text1|user:text2|assistant:text3,tool_use4,tool_use5|user:tool_result6,tool_result4,text7,text8,text8|assistant:thinking9")
}

func TestInputRefOfFoldedDeveloperAsSystemRoleMessage(t *testing.T) {
	config := mustConfig(t, `{"default_profile":{"mid_conversation_system":true}}`)
	checkRefLayout(t, config, `{"model":"m","input":[{"role":"user","content":"u"},{"role":"developer","content":"ctx"}]}`,
		"system:|user:text1|system:text2")
}

// addToolResult puts a real result before the text of an orphan result that arrived first;
// the refs travel with the blocks.
func TestInputRefSurvivesToolResultReordering(t *testing.T) {
	body := `{"model":"m","input":[
	  {"role":"user","content":"u"},
	  {"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
	  {"type":"function_call_output","call_id":"orphan","output":"o"},
	  {"type":"function_call_output","call_id":"c1","output":"r"}]}`
	checkRefLayout(t, mustConfig(t, `{}`), body,
		"system:|user:text1|assistant:tool_use2|user:tool_result4,text3,text3")
}

func TestInputRefOfSynthesizedResultsFollowsEachCall(t *testing.T) {
	body := `{"model":"m","input":[
	  {"role":"user","content":"u"},
	  {"type":"function_call","call_id":"a","name":"f","arguments":"{}"},
	  {"type":"function_call","call_id":"b","name":"f","arguments":"{}"},
	  {"role":"user","content":"next"}]}`
	checkRefLayout(t, mustConfig(t, `{}`), body,
		"system:|user:text1|assistant:tool_use2,tool_use3|user:tool_result2,tool_result3,text4")
}

func TestInputRefOfAssistantAndUserPartsShareTheItemRef(t *testing.T) {
	body := `{"model":"m","input":[
	  {"role":"user","content":[{"type":"input_text","text":"one"},{"type":"input_text","text":"two"}]}]}`
	checkRefLayout(t, mustConfig(t, `{}`), body, "system:|user:text1,text1")
}
