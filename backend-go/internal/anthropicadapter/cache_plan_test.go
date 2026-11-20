package anthropicadapter

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"jad/backend-go/internal/promptcache"
)

// planBody is a conversation with every kind of block an anchor can meet. input[] indices:
// 0 developer (system), 1 user, 2 assistant, 3 user, 4 call, 5 result, 6 developer (folded).
const planBody = `{"model":"m","instructions":"rules","input":[
  {"role":"developer","content":"system prompt"},
  {"role":"user","content":"first"},
  {"role":"assistant","content":[{"type":"output_text","text":"answer"}]},
  {"role":"user","content":"second"},
  {"type":"function_call","call_id":"c1","name":"a","arguments":"{}"},
  {"type":"function_call_output","call_id":"c1","output":"done"},
  {"role":"developer","content":"changing state context"}],
 "tools":[{"type":"function","name":"a","parameters":{}},{"type":"function","name":"b","parameters":{}}]}`

func translatePlan(t *testing.T, config *Config, body string, plan *promptcache.Plan) anthropicRequest {
	t.Helper()
	result, apiErr := translateRequestWithPlan(config, []byte(body), plan)
	if apiErr != nil {
		t.Fatalf("translate %s: %v (%s)", body, apiErr, apiErr.Code)
	}
	return result.Request
}

func advanced(anchors ...promptcache.Anchor) *promptcache.Plan {
	return &promptcache.Plan{Mode: promptcache.ModeAdvanced, Provider: "anthropic", TTL: "5m", Anchors: anchors}
}

func anchor(slot promptcache.SlotName, index int, ttl string) promptcache.Anchor {
	return promptcache.Anchor{Slot: slot, Index: index, Forward: -1, TTL: ttl}
}

func marked(t *testing.T, request anthropicRequest) string {
	t.Helper()
	return strings.Join(markedPaths(t, request), ",")
}

func TestStandardPlanSendsTheTopLevelMarker(t *testing.T) {
	for ttl, want := range map[string]string{
		"":   `{"type":"ephemeral"}`,
		"5m": `{"type":"ephemeral"}`,
		"1h": `{"type":"ephemeral","ttl":"1h"}`,
	} {
		request := translatePlan(t, mustConfig(t, `{}`), planBody, &promptcache.Plan{Mode: promptcache.ModeStandard, Provider: "anthropic", TTL: ttl})
		if got := marked(t, request); got != "top" {
			t.Fatalf("ttl %q: marked %q, want only the top-level marker", ttl, got)
		}
		if got := asJSON(t, request.CacheControl); got != want {
			t.Errorf("ttl %q: marker %s, want %s", ttl, got, want)
		}
	}
}

// A disabled plan marks nothing, and a standard plan sets only the top-level marker.
func TestDisabledPlanMarksNothingAndStandardOnlyTheTopLevel(t *testing.T) {
	config := mustConfig(t, `{}`)
	if got := marked(t, translatePlan(t, config, planBody, &promptcache.Plan{Mode: promptcache.ModeDisabled})); got != "" {
		t.Errorf("disabled plan marked %q", got)
	}
	if got := marked(t, translatePlan(t, config, planBody, nil)); got != "" {
		t.Errorf("nil plan marked %q", got)
	}
	if got := marked(t, translatePlan(t, config, planBody, &promptcache.Plan{Mode: promptcache.ModeStandard})); got != "top" {
		t.Errorf("a standard plan must set only the top-level marker, marked %q", got)
	}
}

func TestAdvancedPlanMarksAllFourSlots(t *testing.T) {
	plan := advanced(
		anchor(promptcache.SlotSystem, 0, "1h"),
		anchor(promptcache.SlotCompaction, 1, "1h"),
		anchor(promptcache.SlotLastTurn, 3, "5m"),
		anchor(promptcache.SlotLastStep, 5, "5m"),
	)
	request := translatePlan(t, mustConfig(t, `{}`), planBody, plan)
	// system1: the developer text; msg0.0: "first"; msg2.0: "second"; msg4.0: the tool_result,
	// not the folded context after it.
	if got := marked(t, request); got != "system1,msg0.0,msg2.0,msg4.0" {
		t.Fatalf("marked %q\n%s", got, asJSON(t, request))
	}
	if request.CacheControl != nil {
		t.Error("advanced mode sends no top-level marker")
	}
	for _, check := range []struct {
		name   string
		marker *cacheControl
		want   string
	}{
		{"system", request.System[1].CacheControl, `{"type":"ephemeral","ttl":"1h"}`},
		{"first", request.Messages[0].Content[0].CacheControl, `{"type":"ephemeral","ttl":"1h"}`},
		{"second", request.Messages[2].Content[0].CacheControl, `{"type":"ephemeral"}`},
		{"result", request.Messages[4].Content[0].CacheControl, `{"type":"ephemeral"}`},
	} {
		if got := asJSON(t, check.marker); got != check.want {
			t.Errorf("%s: marker %s, want %s", check.name, got, check.want)
		}
	}
}

// The compaction slot can be the ceiling of the history: everything before the folded text
// is covered.
func TestAdvancedPlanAnchorAtTheEndOfTheHistorySkipsFoldedText(t *testing.T) {
	request := translatePlan(t, mustConfig(t, `{}`), planBody, advanced(anchor(promptcache.SlotCompaction, 6, "5m")))
	if got := marked(t, request); got != "msg4.0" {
		t.Fatalf("marked %q", got)
	}
}

func TestAdvancedPlanAnchorBelowEveryMessageBlockMarksNothing(t *testing.T) {
	// input[0] is the system prompt: it lives in system, not in the messages.
	request := translatePlan(t, mustConfig(t, `{}`), planBody, advanced(anchor(promptcache.SlotCompaction, 0, "5m")))
	if got := marked(t, request); got != "" {
		t.Fatalf("marked %q", got)
	}
}

func TestAdvancedPlanTwoAnchorsOnOneBlockKeepTheLongerTTL(t *testing.T) {
	for name, anchors := range map[string][]promptcache.Anchor{
		"long first":  {anchor(promptcache.SlotCompaction, 3, "1h"), anchor(promptcache.SlotLastTurn, 3, "5m")},
		"short first": {anchor(promptcache.SlotCompaction, 3, "5m"), anchor(promptcache.SlotLastTurn, 3, "1h")},
	} {
		request := translatePlan(t, mustConfig(t, `{}`), planBody, advanced(anchors...))
		if got := marked(t, request); got != "msg2.0" {
			t.Fatalf("%s: marked %q, want one marker", name, got)
		}
		if got := asJSON(t, request.Messages[2].Content[0].CacheControl); got != `{"type":"ephemeral","ttl":"1h"}` {
			t.Errorf("%s: marker %s, want the 1h marker", name, got)
		}
	}
}

func TestAdvancedPlanSystemSlotFallsBackToTheLastTool(t *testing.T) {
	body := `{"model":"m","input":[{"role":"user","content":"hi"}],
	  "tools":[{"type":"function","name":"a","parameters":{}},{"type":"function","name":"b","parameters":{}}]}`
	request := translatePlan(t, mustConfig(t, `{}`), body, advanced(anchor(promptcache.SlotSystem, -1, "1h")))
	if got := marked(t, request); got != "tool1" {
		t.Fatalf("marked %q", got)
	}
	if got := asJSON(t, request.Tools[1].CacheControl); got != `{"type":"ephemeral","ttl":"1h"}` {
		t.Errorf("tool marker %s", got)
	}
	// Neither system nor tools: nothing to mark.
	request = translatePlan(t, mustConfig(t, `{}`), `{"model":"m","input":"hi"}`, advanced(anchor(promptcache.SlotSystem, -1, "5m")))
	if got := marked(t, request); got != "" {
		t.Fatalf("marked %q", got)
	}
}

// The system slot and a message anchor never share a marker, even when the only message
// block is the one the system slot would otherwise reach.
func TestAdvancedPlanSystemSlotStaysOutOfTheMessages(t *testing.T) {
	request := translatePlan(t, mustConfig(t, `{}`), `{"model":"m","instructions":"rules","input":"hi"}`,
		advanced(anchor(promptcache.SlotSystem, 0, "1h"), anchor(promptcache.SlotLastTurn, 0, "5m")))
	if got := marked(t, request); got != "system0,msg0.0" {
		t.Fatalf("marked %q", got)
	}
}

func TestAdvancedPlanSkipsRoleSystemMessages(t *testing.T) {
	config := mustConfig(t, `{"default_profile":{"mid_conversation_system":true}}`)
	body := `{"model":"m","input":[{"role":"user","content":"u"},{"role":"assistant","content":"a"},{"role":"developer","content":"ctx"}]}`
	request := translatePlan(t, config, body, advanced(anchor(promptcache.SlotLastStep, 2, "5m")))
	if got := marked(t, request); got != "msg1.0" {
		t.Fatalf("marked %q\n%s", got, asJSON(t, request))
	}
}

func TestAdvancedPlanSkipsThinkingBlocks(t *testing.T) {
	body := `{"model":"m","input":[{"role":"user","content":"go"},
	  {"type":"reasoning","id":"rs","summary":[],"encrypted_content":"[{\"type\":\"thinking\",\"thinking\":\"t\",\"signature\":\"S\"}]"}]}`
	request := translatePlan(t, mustConfig(t, `{}`), body, advanced(anchor(promptcache.SlotLastStep, 1, "5m")))
	if got := marked(t, request); got != "msg0.0" {
		t.Fatalf("a thinking block must not carry the marker, marked %q\n%s", got, asJSON(t, request))
	}
}

// Blocks the translation never produces (empty text, redacted thinking) and blocks without an
// input origin are checked on the resolver directly.
func TestBlockAtOrBeforeRules(t *testing.T) {
	messages := []anthropicMessage{
		{Role: "user", Content: []anthropicBlock{{Type: "text", Text: "keep", inputRef: 1}}},
		{Role: "assistant", Content: []anthropicBlock{
			{Type: "text", Text: "", inputRef: 2},
			{Type: "redacted_thinking", inputRef: 2},
			{Type: "thinking", inputRef: 2},
			{Type: "text", Text: "folded", inputRef: 2, folded: true},
			{Type: "text", Text: "no origin"},
		}},
		{Role: "system", Content: []anthropicBlock{{Type: "text", Text: "note", inputRef: 2}}},
	}
	if got := blockAtOrBefore(messages, 5); got == nil || got.Text != "keep" {
		t.Fatalf("got %+v", got)
	}
	if got := blockAtOrBefore(messages, -1); got != nil {
		t.Fatalf("an anchor before every block must find nothing, got %+v", got)
	}
	if got := blockAtOrBefore(nil, 3); got != nil {
		t.Fatalf("no messages: %+v", got)
	}
}

// The anchor index is an input[] index; a block's ref is input index + 1.
func TestBlockAtOrBeforeBoundary(t *testing.T) {
	messages := []anthropicMessage{
		{Role: "user", Content: []anthropicBlock{{Type: "text", Text: "a", inputRef: 3}}},
		{Role: "assistant", Content: []anthropicBlock{{Type: "text", Text: "b", inputRef: 4}}},
	}
	if got := blockAtOrBefore(messages, 3); got == nil || got.Text != "b" {
		t.Errorf("index 3 reaches ref 4: %+v", got)
	}
	if got := blockAtOrBefore(messages, 2); got == nil || got.Text != "a" {
		t.Errorf("index 2 reaches ref 3 only: %+v", got)
	}
	if got := blockAtOrBefore(messages, 1); got != nil {
		t.Errorf("index 1 reaches nothing: %+v", got)
	}
}

// addToolResult moves a real result in front of an earlier orphan result's text, so the
// marker may sit before or after the position the input order suggests, but identical input
// always gives the identical request.
func TestAdvancedPlanIsDeterministicAcrossToolResultReordering(t *testing.T) {
	body := `{"model":"m","input":[
	  {"role":"user","content":"u"},
	  {"type":"function_call","call_id":"c1","name":"f","arguments":"{}"},
	  {"type":"function_call_output","call_id":"orphan","output":"o"},
	  {"type":"function_call_output","call_id":"c1","output":"r"}]}`
	plan := advanced(anchor(promptcache.SlotLastTurn, 2, "5m"))
	first := translatePlan(t, mustConfig(t, `{}`), body, plan)
	// The orphan text (input[2], ref 3) comes after the result of input[3] on the wire, and the
	// anchor reaches ref 3 only: its last block carries the marker.
	if got := marked(t, first); got != "msg2.2" {
		t.Fatalf("marked %q\n%s", got, asJSON(t, first))
	}
	second := translatePlan(t, mustConfig(t, `{}`), body, plan)
	if asJSON(t, first) != asJSON(t, second) {
		t.Fatal("the same input and plan must give the same request")
	}
	// Reaching the result (ref 4) puts the marker on the last block of that message.
	later := translatePlan(t, mustConfig(t, `{}`), body, advanced(anchor(promptcache.SlotLastTurn, 3, "5m")))
	if got := marked(t, later); got != "msg2.2" {
		t.Fatalf("marked %q", got)
	}
}

func TestMakeCacheControl(t *testing.T) {
	for ttl, want := range map[string]string{
		"": `{"type":"ephemeral"}`, "5m": `{"type":"ephemeral"}`, "1h": `{"type":"ephemeral","ttl":"1h"}`,
	} {
		if got := asJSON(t, makeCacheControl(ttl)); got != want {
			t.Errorf("makeCacheControl(%q) = %s, want %s", ttl, got, want)
		}
	}
}

func TestTTLRankFollowsThePlugin(t *testing.T) {
	if !(ttlRank("1h") > ttlRank("5m") && ttlRank("5m") > ttlRank("bogus")) {
		t.Fatalf("ranks 1h=%d 5m=%d bogus=%d", ttlRank("1h"), ttlRank("5m"), ttlRank("bogus"))
	}
}

// The plan travels on the request context the in-process transport passes on.
func TestHandlerAppliesThePlanFromTheRequestContext(t *testing.T) {
	upstream, calls := fakeAnthropic(t, 200, messageBody, nil)
	config := mustConfig(t, `{"upstream":{"base_url":"`+upstream.URL+`"}}`)
	handler := NewHandler(config, nil)
	send := func(plan *promptcache.Plan) string {
		request := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"claude-x","instructions":"rules","input":"hi"}`))
		request.Header.Set("Authorization", "Bearer t")
		if plan != nil {
			request = request.WithContext(promptcache.WithPlan(request.Context(), *plan))
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != 200 {
			t.Fatalf("status %d: %s", recorder.Code, recorder.Body.String())
		}
		return (*calls)[len(*calls)-1].Body
	}
	if body := send(nil); strings.Contains(body, "cache_control") {
		t.Errorf("without a plan no marker is sent: %s", body)
	}
	if body := send(advanced(anchor(promptcache.SlotSystem, -1, "5m"))); !strings.Contains(body, `"system":[{"type":"text","text":"rules","cache_control":{"type":"ephemeral"}}]`) {
		t.Errorf("an advanced plan marks the system block: %s", body)
	}
	body := send(&promptcache.Plan{Mode: promptcache.ModeStandard, Provider: "anthropic", TTL: "1h"})
	if !strings.Contains(body, `"cache_control":{"type":"ephemeral","ttl":"1h"}`) || strings.Contains(body, `"text":"rules","cache_control"`) {
		t.Errorf("a standard plan must send the top-level marker only: %s", body)
	}
	body = send(&promptcache.Plan{Mode: promptcache.ModeDisabled})
	if strings.Contains(body, "cache_control") {
		t.Errorf("a disabled plan must send no marker: %s", body)
	}
}

func TestHasExtraBodyCacheControlPerProfile(t *testing.T) {
	config := mustConfig(t, `{"models":[
	  {"match":"^claude-raw","extra_body":{"cache_control":{"type":"ephemeral","ttl":"1h"}}},
	  {"match":"^claude-plain","extra_body":{"top_k":5}}],
	 "default_profile":{}}`)
	for model, want := range map[string]bool{"claude-raw-1": true, "claude-plain": false, "other": false} {
		if got := config.HasExtraBodyCacheControl(model); got != want {
			t.Errorf("%s: %t, want %t", model, got, want)
		}
	}
	withDefault := mustConfig(t, `{"default_profile":{"extra_body":{"cache_control":{"type":"ephemeral"}}}}`)
	if !withDefault.HasExtraBodyCacheControl("anything") {
		t.Error("the default profile's extra_body counts for models no pattern matches")
	}
}
