package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/session"
	"jad/backend-go/internal/transcript"
)

func TestParseOptionalClientMessageID(t *testing.T) {
	maxValid := strings.Repeat("x", transcript.ClientMessageIDMaxBytes)
	maxEscaped := strings.Repeat(`\u0041`, transcript.ClientMessageIDMaxBytes)
	wantEscaped := strings.Repeat("A", transcript.ClientMessageIDMaxBytes)
	if len(`"`+maxEscaped+`"`) != maxEncodedClientMessageIDBytes {
		t.Fatalf("encoded length = %d, want %d", len(`"`+maxEscaped+`"`), maxEncodedClientMessageIDBytes)
	}

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty slice", raw: "", want: ""},
		{name: "whitespace only", raw: " \t\r\n", want: ""},
		{name: "empty string", raw: `""`, want: ""},
		{name: "empty string with outer whitespace", raw: " \n	\"\"\r ", want: ""},
		{name: "one byte", raw: `"a"`, want: "a"},
		{name: "max decoded length", raw: `"` + maxValid + `"`, want: maxValid},
		{name: "one over decoded length", raw: `"` + maxValid + `y"`, want: ""},
		{name: "printable endpoints", raw: `" ~"`, want: " ~"},
		{name: "spaces preserved untrimmed", raw: `"  tok  "`, want: "  tok  "},
		{name: "quotes backslashes slashes", raw: `"a\"b\\c\/d"`, want: `a"b\c/d`},
		{name: "escaped ascii", raw: `"\u0020\u0041\u007e"`, want: " A~"},
		{name: "exact encoded upper bound", raw: `"` + maxEscaped + `"`, want: wantEscaped},
		{name: "exact encoded upper bound with outer space", raw: "\n	 \"" + maxEscaped + "\" ", want: wantEscaped},
		{name: "one over encoded upper bound", raw: `"` + maxEscaped + `\u0041"`, want: ""},
		{name: "null", raw: `null`, want: ""},
		{name: "true", raw: `true`, want: ""},
		{name: "false", raw: `false`, want: ""},
		{name: "zero", raw: `0`, want: ""},
		{name: "integer", raw: `42`, want: ""},
		{name: "float", raw: `-1.5`, want: ""},
		{name: "empty object", raw: `{}`, want: ""},
		{name: "object", raw: `{"client_message_id":"x"}`, want: ""},
		{name: "empty array", raw: `[]`, want: ""},
		{name: "array", raw: `["x"]`, want: ""},
		{name: "tab escape", raw: `"a\tb"`, want: ""},
		{name: "tab unicode escape", raw: `"a\u0009b"`, want: ""},
		{name: "newline escape", raw: `"a\nb"`, want: ""},
		{name: "newline unicode escape", raw: `"a\u000ab"`, want: ""},
		{name: "carriage return escape", raw: `"a\rb"`, want: ""},
		{name: "nul escape", raw: `"a\u0000b"`, want: ""},
		{name: "unit separator escape", raw: `"a\u001fb"`, want: ""},
		{name: "del escape", raw: `"a\u007fb"`, want: ""},
		{name: "raw control in quotes", raw: "\"a\nb\"", want: ""},
		{name: "raw del in quotes", raw: "\"a\x7fb\"", want: ""},
		{name: "non-ascii utf8", raw: `"café"`, want: ""},
		{name: "non-ascii escaped", raw: `"caf\u00e9"`, want: ""},
		{name: "control-high escaped", raw: `"\u0080"`, want: ""},
		{name: "emoji", raw: `"😀"`, want: ""},
		{name: "lone surrogate", raw: `"\ud800"`, want: ""},
		{name: "invalid utf8 byte", raw: "\"a\xffb\"", want: ""},
		{name: "unterminated string", raw: `"abc`, want: ""},
		{name: "unescaped middle quote", raw: `"a"b"`, want: ""},
		{name: "invalid escape", raw: `"a\xb"`, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseOptionalClientMessageID([]byte(tc.raw)); got != tc.want {
				t.Fatalf("parseOptionalClientMessageID(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
	if got := parseOptionalClientMessageID(nil); got != "" {
		t.Fatalf("parseOptionalClientMessageID(nil) = %q, want empty", got)
	}

	// Oversized valid JSON strings are dropped before decoding, with zero allocations.
	huge := []byte(`"` + strings.Repeat("a", 65536) + `"`)
	if got := parseOptionalClientMessageID(huge); got != "" {
		t.Fatalf("huge value = %q, want empty", got)
	}
	if allocs := testing.AllocsPerRun(50, func() {
		if parseOptionalClientMessageID(huge) != "" {
			t.Fatal("huge value should be empty")
		}
	}); allocs != 0 {
		t.Fatalf("oversized token allocs = %v, want 0", allocs)
	}

	// Returned strings do not retain mutable views into request buffers.
	buf := []byte(`"owned-token"`)
	token := parseOptionalClientMessageID(buf)
	copy(buf, `"mutated-xxx"`)
	if token != "owned-token" {
		t.Fatalf("token mutated with buffer: %q", token)
	}
}

func TestReadRunBodyClientMessageIDScannerAndCompatibility(t *testing.T) {
	limits := RunInputLimits{MaxImages: 1, MaxImageBytes: 1024, MaxFiles: 1, MaxFileBytes: 1024}
	read := func(raw string, baseBytes int64) (runRequest, error) {
		request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(raw))
		return readRunBody(httptest.NewRecorder(), request, baseBytes, baseBytes, limits)
	}

	cases := []struct {
		name        string
		raw         string
		wantToken   string
		wantInput   string
		wantExecute bool
	}{
		{
			name:      "duplicate valid keeps last",
			raw:       `{"input":"hi","client_message_id":"first","client_message_id":"second"}`,
			wantToken: "second",
			wantInput: `"hi"`,
		},
		{
			name:      "duplicate valid then null clears",
			raw:       `{"input":"hi","client_message_id":"first","client_message_id":null}`,
			wantToken: "",
			wantInput: `"hi"`,
		},
		{
			name:      "duplicate valid then number clears",
			raw:       `{"input":"hi","client_message_id":"first","client_message_id":123}`,
			wantToken: "",
			wantInput: `"hi"`,
		},
		{
			name:      "duplicate valid then empty clears",
			raw:       `{"input":"hi","client_message_id":"first","client_message_id":""}`,
			wantToken: "",
			wantInput: `"hi"`,
		},
		{
			name:      "duplicate valid then overlong clears",
			raw:       `{"input":"hi","client_message_id":"first","client_message_id":"` + strings.Repeat("x", 129) + `"}`,
			wantToken: "",
			wantInput: `"hi"`,
		},
		{
			name:      "duplicate valid then non-ascii clears",
			raw:       `{"input":"hi","client_message_id":"first","client_message_id":"café"}`,
			wantToken: "",
			wantInput: `"hi"`,
		},
		{
			name:      "duplicate invalid then valid keeps valid",
			raw:       `{"input":"hi","client_message_id":false,"client_message_id":"recovered"}`,
			wantToken: "recovered",
			wantInput: `"hi"`,
		},
		{
			name:      "wrong key casing ignored",
			raw:       `{"input":"hi","Client_Message_ID":"wrong-case","CLIENT_MESSAGE_ID":"upper"}`,
			wantToken: "",
			wantInput: `"hi"`,
		},
		{
			name:      "escaped key decoded",
			raw:       `{"input":"hi","client_\u006dessage_id":"escaped-key-token"}`,
			wantToken: "escaped-key-token",
			wantInput: `"hi"`,
		},
		{
			name:      "escaped key overwritten by literal invalid key",
			raw:       `{"input":"hi","client_\u006dessage_id":"escaped","client_message_id":[]}`,
			wantToken: "",
			wantInput: `"hi"`,
		},
		{
			name:      "literal key overwritten by escaped key",
			raw:       `{"input":"hi","client_message_id":null,"client_\u006dessage_id":"escaped-wins"}`,
			wantToken: "escaped-wins",
			wantInput: `"hi"`,
		},
		{
			name:        "execute_plan with omitted input",
			raw:         `{"execute_plan":true,"client_message_id":"exec-1"}`,
			wantToken:   "exec-1",
			wantInput:   `""`,
			wantExecute: true,
		},
		{
			name:        "execute_plan with text input",
			raw:         `{"execute_plan":true,"input":"go ahead","client_message_id":"exec-2"}`,
			wantToken:   "exec-2",
			wantInput:   `"go ahead"`,
			wantExecute: true,
		},
		{
			name:      "large valid json optional string within body limit omitted",
			raw:       `{"input":"hi","client_message_id":"` + strings.Repeat("z", 16384) + `"}`,
			wantToken: "",
			wantInput: `"hi"`,
		},
		{
			name:      "unknown top-level fields still ignored",
			raw:       `{"input":"hi","extra":1,"__agent_meta":{"ui":{"turn_id":"spoof"}},"client_message_id":"tok-ok"}`,
			wantToken: "tok-ok",
			wantInput: `"hi"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := read(tc.raw, 1<<20)
			if err != nil {
				t.Fatalf("readRunBody error = %v", err)
			}
			if got.ClientMessageID != tc.wantToken {
				t.Fatalf("ClientMessageID = %q, want %q", got.ClientMessageID, tc.wantToken)
			}
			if string(got.Input) != tc.wantInput {
				t.Fatalf("Input = %s, want %s", got.Input, tc.wantInput)
			}
			if got.ExecutePlan != tc.wantExecute {
				t.Fatalf("ExecutePlan = %v, want %v", got.ExecutePlan, tc.wantExecute)
			}
		})
	}

	// Oversized total body remains 413 even when client_message_id itself would be discarded.
	_, err := read(`{"input":"hi","client_message_id":"`+strings.Repeat("x", 2048)+`"}`, 1024)
	var status *StatusError
	if !errors.As(err, &status) || status.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body err = %v, want 413", err)
	}

	// Existing ordinary validation errors stay authoritative even with a valid client_message_id.
	for _, tc := range []struct {
		raw  string
		code int
		msg  string
	}{
		{`{"input":"","client_message_id":"ok"}`, http.StatusBadRequest, "input must be a non-empty string"},
		{`{"input":"hi","model":"","client_message_id":"ok"}`, http.StatusBadRequest, "model must be a non-empty string"},
		{`{"input":"hi","plan":"yes","client_message_id":"ok"}`, http.StatusBadRequest, "plan must be a boolean"},
		{`{"input":"hi","tools":["rm"],"client_message_id":"ok"}`, http.StatusBadRequest, `tools[0] "rm" is not a native tool`},
		{`{"execute_plan":true,"plan":true,"client_message_id":"ok"}`, http.StatusBadRequest, "execute_plan carries out a plan, so it cannot run in plan mode"},
		{`{"input":[{"type":"text","text":"x","__agent_meta":{}}],"client_message_id":"ok"}`, http.StatusBadRequest, `input part 1 has an unknown field "__agent_meta"`},
	} {
		_, err := read(tc.raw, 1<<20)
		var st *StatusError
		if !errors.As(err, &st) || st.Code != tc.code || !strings.Contains(st.Message, tc.msg) {
			t.Errorf("%s: got %v, want %d %q", tc.raw, err, tc.code, tc.msg)
		}
	}
}

// Fake RunSession proves HTTP transport handoff into RunOptions.ClientMessageID;
// durable transcript persistence of that field is proven by the accepted Step 5 tests.
func TestRunRouteClientMessageIDHandoff(t *testing.T) {
	const completed = `{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`

	type capturedRun struct {
		input           string
		clientMessageID string
		turnID          string
		plan            bool
		executePlan     bool
		tools           []string
		outputFormat    string
	}
	var captured []capturedRun
	runner := runnerFunc(func(_ context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		captured = append(captured, capturedRun{
			input:           string(input),
			clientMessageID: options.ClientMessageID,
			turnID:          options.TurnID,
			plan:            options.Plan,
			executePlan:     options.ExecutePlan,
			tools:           slices.Clone(options.Tools),
			outputFormat:    string(options.OutputFormat),
		})
		return session.RunResult{TurnID: options.TurnID, Event: json.RawMessage(completed)}, nil
	})
	resolver := &fakeResolver{resolved: ResolvedSession{Reference: "canonical-run", Profile: "dev", Runner: runner}}
	handler := testHandler(t, resolver, Config{
		APIToken:            testAPIToken,
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
	})
	defer handler.Close()

	postRun := func(rawBody string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/sessions/session-run/run?profile=dev", strings.NewReader(rawBody))
		request.Header.Set("Authorization", "Bearer "+testAPIToken)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	maxToken := strings.Repeat("m", transcript.ClientMessageIDMaxBytes)
	cases := []struct {
		name       string
		body       string
		wantToken  string
		wantInput  string
		wantPlan   bool
		wantExec   bool
		wantTools  []string
		wantOutFmt string
	}{
		{name: "no token", body: `{"input":"hello","model":"m1","plan":true,"tools":["lsp"],"output_format":{"type":"json_schema","name":"Answer_1","schema":{}}}`, wantToken: "", wantInput: `"hello"`, wantPlan: true, wantTools: []string{"lsp"}, wantOutFmt: `{"type":"json_schema","name":"Answer_1","schema":{}}`},
		{name: "plain valid", body: `{"input":"hello","client_message_id":"tok-1"}`, wantToken: "tok-1", wantInput: `"hello"`},
		{name: "spaces preserved", body: `{"input":"hello","client_message_id":"  tok  "}`, wantToken: "  tok  ", wantInput: `"hello"`},
		{name: "max length", body: `{"input":"hello","client_message_id":"` + maxToken + `"}`, wantToken: maxToken, wantInput: `"hello"`},
		{name: "escaped ascii", body: `{"input":"hello","client_message_id":"\u0041\"\\~"}`, wantToken: `A"\~`, wantInput: `"hello"`},
		{name: "null", body: `{"input":"hello","client_message_id":null}`, wantToken: "", wantInput: `"hello"`},
		{name: "bool", body: `{"input":"hello","client_message_id":true}`, wantToken: "", wantInput: `"hello"`},
		{name: "number", body: `{"input":"hello","client_message_id":42}`, wantToken: "", wantInput: `"hello"`},
		{name: "object", body: `{"input":"hello","client_message_id":{"id":"x"}}`, wantToken: "", wantInput: `"hello"`},
		{name: "array", body: `{"input":"hello","client_message_id":["x"]}`, wantToken: "", wantInput: `"hello"`},
		{name: "empty string", body: `{"input":"hello","client_message_id":""}`, wantToken: "", wantInput: `"hello"`},
		{name: "too long", body: `{"input":"hello","client_message_id":"` + maxToken + `x"}`, wantToken: "", wantInput: `"hello"`},
		{name: "newline", body: `{"input":"hello","client_message_id":"a\nb"}`, wantToken: "", wantInput: `"hello"`},
		{name: "del", body: `{"input":"hello","client_message_id":"a\u007fb"}`, wantToken: "", wantInput: `"hello"`},
		{name: "non-ascii", body: `{"input":"hello","client_message_id":"café"}`, wantToken: "", wantInput: `"hello"`},
		{name: "oversized within max_body_bytes", body: `{"input":"hello","client_message_id":"` + strings.Repeat("z", 2048) + `"}`, wantToken: "", wantInput: `"hello"`},
		{name: "duplicate valid then invalid", body: `{"input":"hello","client_message_id":"first","client_message_id":0}`, wantToken: "", wantInput: `"hello"`},
		{name: "duplicate invalid then valid", body: `{"input":"hello","client_message_id":0,"client_message_id":"second"}`, wantToken: "second", wantInput: `"hello"`},
		{name: "execute_plan optional input", body: `{"execute_plan":true,"client_message_id":"exec-tok"}`, wantToken: "exec-tok", wantInput: `""`, wantExec: true},
		{name: "parts array without token", body: `{"input":[{"type":"text","text":"look"}]}`, wantToken: "", wantInput: `{"type":"message","role":"user","content":[{"type":"input_text","text":"look"}]}`},
		{name: "parts array with token", body: `{"input":[{"type":"text","text":"look"}],"client_message_id":"parts-tok"}`, wantToken: "parts-tok", wantInput: `{"type":"message","role":"user","content":[{"type":"input_text","text":"look"}]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(captured)
			response := postRun(tc.body)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
			}
			if len(captured) != before+1 {
				t.Fatalf("captured = %d, want %d", len(captured), before+1)
			}
			got := captured[before]
			if got.clientMessageID != tc.wantToken {
				t.Fatalf("RunOptions.ClientMessageID = %q, want %q", got.clientMessageID, tc.wantToken)
			}
			if got.input != tc.wantInput {
				t.Fatalf("input = %s, want %s", got.input, tc.wantInput)
			}
			if !strings.HasPrefix(got.turnID, "web-") {
				t.Fatalf("TurnID = %q, want web- prefix", got.turnID)
			}
			if got.plan != tc.wantPlan || got.executePlan != tc.wantExec || !slices.Equal(got.tools, tc.wantTools) || got.outputFormat != tc.wantOutFmt {
				t.Fatalf("options mismatch: %+v", got)
			}
			events := parseEvents(t, response.Body.String())
			if len(events) == 0 || events[0].name != "run" {
				t.Fatalf("first event = %+v", events)
			}
			if strings.Contains(string(events[0].data), "client_message_id") || (tc.wantToken != "" && strings.Contains(string(events[0].data), tc.wantToken)) {
				t.Fatalf("run summary leaked correlation token: %s", events[0].data)
			}
		})
	}

	resolver.mu.Lock()
	if len(resolver.calls) == 0 || resolver.calls[0] != [3]string{"session-run", "dev", "m1"} {
		t.Fatalf("first resolver call = %#v", resolver.calls)
	}
	resolver.mu.Unlock()

	// Token from an earlier run is never reused on a subsequent tokenless run or a profile run.
	before := len(captured)
	if resp := postRun(`{"input":"hello"}`); resp.Code != http.StatusOK {
		t.Fatalf("follow-up status = %d", resp.Code)
	}
	if captured[before].clientMessageID != "" {
		t.Fatalf("follow-up run inherited token %q", captured[before].clientMessageID)
	}
	profileStarter := handler.ProfileRuns()
	handle, err := profileStarter.StartProfileRun(context.Background(), ProfileRunRequest{
		Reference: "session-run",
		Profile:   "dev",
		Message:   "from profile",
		Caller:    "caller-1",
	})
	if err != nil {
		t.Fatalf("StartProfileRun: %v", err)
	}
	<-handle.Done()
	if captured[before+1].clientMessageID != "" {
		t.Fatalf("profile run got token %q, want empty", captured[before+1].clientMessageID)
	}

	// Authoritative body limit and input validation errors remain unchanged.
	if resp := postRun(`{"input":"hello","client_message_id":"` + strings.Repeat("x", 4096) + `"}`); resp.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("over-limit body status = %d, want 413", resp.Code)
	}
	if resp := postRun(`{"input":[{"type":"text","text":"hi","__agent_meta":{}}],"client_message_id":"tok"}`); resp.Code != http.StatusBadRequest {
		t.Fatalf("reserved field in input status = %d, want 400", resp.Code)
	}
	if len(captured) != before+2 {
		t.Fatalf("rejected requests reached runner: %d", len(captured))
	}
}

func TestSteerRouteClientMessageIDAndSequence(t *testing.T) {
	started := make(chan string, 1)
	release := make(chan struct{})
	closedCh := make(chan []session.SteerMessage, 1)
	done := make(chan struct{})

	runner := runnerFunc(func(ctx context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		started <- options.TurnID
		select {
		case <-release:
		case <-ctx.Done():
		}
		closedCh <- options.Steer.CloseMessages()
		return session.RunResult{}, ctx.Err()
	})
	resolver := &fakeResolver{resolved: ResolvedSession{Reference: "canonical-steer-corr", Runner: runner}}
	handler := testHandler(t, resolver, Config{
		APIToken:            testAPIToken,
		MaxBodyBytes:        4096,
		SSEMaxBufferedBytes: 4096,
		RunStateRetention:   time.Minute,
		SteerMaxPending:     20,
	})
	defer handler.Close()

	// No running run -> 404 even with client_message_id.
	if resp := postSteer(t, handler, `{"input":"hi","client_message_id":"tok"}`); resp.Code != http.StatusNotFound {
		t.Fatalf("steer without run = %d, want 404", resp.Code)
	}

	start := httptest.NewRequest(http.MethodPost, "/api/sessions/session-steer/run", strings.NewReader(`{"input":"hello"}`))
	start.Header.Set("Authorization", "Bearer "+testAPIToken)
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), start)
		close(done)
	}()

	var turnID string
	select {
	case turnID = <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("the run did not start")
	}

	type steerResp struct {
		Steer struct {
			TurnID   string  `json:"turn_id"`
			Pending  int     `json:"pending"`
			Sequence *uint64 `json:"sequence"`
		} `json:"steer"`
	}

	maxToken := strings.Repeat("s", transcript.ClientMessageIDMaxBytes)
	acceptedCases := []struct {
		name      string
		body      string
		wantInput string
		wantToken string
	}{
		{name: "valid token", body: `{"input":"same text","client_message_id":"steer-1"}`, wantInput: `"same text"`, wantToken: "steer-1"},
		{name: "same text same token is distinct", body: `{"input":"same text","client_message_id":"steer-1"}`, wantInput: `"same text"`, wantToken: "steer-1"},
		{name: "no token", body: `{"input":"legacy"}`, wantInput: `"legacy"`, wantToken: ""},
		{name: "spaces and escaped key", body: `{"input":"sp","client_\u006dessage_id":"  sp  "}`, wantInput: `"sp"`, wantToken: "  sp  "},
		{name: "max length", body: `{"input":"max","client_message_id":"` + maxToken + `"}`, wantInput: `"max"`, wantToken: maxToken},
		{name: "escaped ascii", body: `{"input":"esc","client_message_id":"\u0041\"\\~"}`, wantInput: `"esc"`, wantToken: `A"\~`},
		{name: "null token", body: `{"input":"i-null","client_message_id":null}`, wantInput: `"i-null"`, wantToken: ""},
		{name: "bool token", body: `{"input":"i-bool","client_message_id":false}`, wantInput: `"i-bool"`, wantToken: ""},
		{name: "number token", body: `{"input":"i-num","client_message_id":99}`, wantInput: `"i-num"`, wantToken: ""},
		{name: "array token", body: `{"input":"i-arr","client_message_id":["x"]}`, wantInput: `"i-arr"`, wantToken: ""},
		{name: "object token", body: `{"input":"i-obj","client_message_id":{"id":"x"}}`, wantInput: `"i-obj"`, wantToken: ""},
		{name: "empty token", body: `{"input":"i-empty","client_message_id":""}`, wantInput: `"i-empty"`, wantToken: ""},
		{name: "overlong token", body: `{"input":"i-long","client_message_id":"` + maxToken + `z"}`, wantInput: `"i-long"`, wantToken: ""},
		{name: "control token", body: `{"input":"i-ctrl","client_message_id":"a\nb"}`, wantInput: `"i-ctrl"`, wantToken: ""},
		{name: "del token", body: `{"input":"i-del","client_message_id":"a\u007fb"}`, wantInput: `"i-del"`, wantToken: ""},
		{name: "non-ascii token", body: `{"input":"i-utf","client_message_id":"café"}`, wantInput: `"i-utf"`, wantToken: ""},
		{name: "oversized within limit", body: `{"input":"i-big","client_message_id":"` + strings.Repeat("b", 2048) + `"}`, wantInput: `"i-big"`, wantToken: ""},
		{name: "duplicate valid then invalid", body: `{"input":"i-dup","client_message_id":"ok","client_message_id":123}`, wantInput: `"i-dup"`, wantToken: ""},
	}

	checkAccepted := func(idx int, body, wantToken string) {
		t.Helper()
		resp := postSteer(t, handler, body)
		if resp.Code != http.StatusAccepted {
			t.Fatalf("case %d: status = %d, body = %s", idx, resp.Code, resp.Body.String())
		}
		if strings.Contains(resp.Body.String(), "client_message_id") {
			t.Fatalf("steer response echoed client_message_id: %s", resp.Body.String())
		}
		if wantToken != "" && strings.Contains(resp.Body.String(), wantToken) {
			t.Fatalf("steer response echoed token %q: %s", wantToken, resp.Body.String())
		}
		var got steerResp
		if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode steer response: %v", err)
		}
		wantSeq := uint64(idx + 1)
		if got.Steer.TurnID != turnID || got.Steer.Pending != idx+1 || got.Steer.Sequence == nil || *got.Steer.Sequence != wantSeq {
			t.Fatalf("case %d: got %+v, want turn_id=%q pending=%d sequence=%d", idx, got.Steer, turnID, idx+1, wantSeq)
		}
	}

	for i, tc := range acceptedCases {
		checkAccepted(i, tc.body, tc.wantToken)
	}

	// Rejected requests (unknown fields, reserved input fields, invalid input, oversized body)
	// fail with existing statuses and consume no sequence.
	for _, tc := range []struct {
		name string
		body string
		code int
		sub  string
	}{
		{name: "unknown extra", body: `{"input":"x","extra":1}`, code: http.StatusBadRequest, sub: "the body takes input and client_message_id"},
		{name: "wrong case client_message_id", body: `{"input":"x","Client_Message_ID":"tok"}`, code: http.StatusBadRequest, sub: "unknown field Client_Message_ID"},
		{name: "top-level reserved field", body: `{"input":"x","__agent_meta":{}}`, code: http.StatusBadRequest, sub: "unknown field __agent_meta"},
		{name: "input part reserved field", body: `{"input":[{"type":"text","text":"x","__agent_meta":{}}],"client_message_id":"tok"}`, code: http.StatusBadRequest, sub: "__agent_meta"},
		{name: "input item reserved field", body: `{"input":[{"type":"message","role":"user","content":"x","__agent_meta":{}}],"client_message_id":"tok"}`, code: http.StatusBadRequest, sub: "input"},
		{name: "oversized body", body: `{"input":"x","client_message_id":"` + strings.Repeat("q", 5000) + `"}`, code: http.StatusRequestEntityTooLarge, sub: "too large"},
	} {
		resp := postSteer(t, handler, tc.body)
		if resp.Code != tc.code || !strings.Contains(resp.Body.String(), tc.sub) {
			t.Fatalf("%s: got %d %s, want %d containing %q", tc.name, resp.Code, resp.Body.String(), tc.code, tc.sub)
		}
	}

	// Next valid steer gets the immediately following sequence (errors consumed nothing), then fills the queue.
	afterErrIdx := len(acceptedCases)
	checkAccepted(afterErrIdx, `{"input":"after-errors","client_message_id":"after-err"}`, "after-err")
	checkAccepted(afterErrIdx+1, `{"input":"fill-20"}`, "")

	if resp := postSteer(t, handler, `{"input":"overflow","client_message_id":"over"}`); resp.Code != http.StatusConflict {
		t.Fatalf("full queue status = %d %s, want 409", resp.Code, resp.Body.String())
	}

	close(release)
	var drained []session.SteerMessage
	select {
	case drained = <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for closed steer messages")
	}

	// While runnerFunc closed the queue but before handleRunStart finishes (actually runnerFunc returned
	// right after sending to closedCh, so wait for done and check 404 after finish).
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("run did not finish")
	}
	if resp := postSteer(t, handler, `{"input":"too late","client_message_id":"late"}`); resp.Code != http.StatusNotFound {
		t.Fatalf("post-finish steer = %d %s, want 404", resp.Code, resp.Body.String())
	}

	wantAll := append(slices.Clone(acceptedCases),
		struct {
			name, body, wantInput, wantToken string
		}{name: "after-errors", wantInput: `"after-errors"`, wantToken: "after-err"},
		struct {
			name, body, wantInput, wantToken string
		}{name: "fill-20", wantInput: `"fill-20"`, wantToken: ""},
	)
	if len(drained) != len(wantAll) {
		t.Fatalf("drained len = %d, want %d", len(drained), len(wantAll))
	}
	for i, msg := range drained {
		if string(msg.Input) != wantAll[i].wantInput {
			t.Errorf("msg %d (%s): Input = %s, want %s", i, wantAll[i].name, msg.Input, wantAll[i].wantInput)
		}
		if msg.ClientMessageID != wantAll[i].wantToken {
			t.Errorf("msg %d (%s): ClientMessageID = %q, want %q", i, wantAll[i].name, msg.ClientMessageID, wantAll[i].wantToken)
		}
		if msg.Sequence != uint64(i+1) {
			t.Errorf("msg %d (%s): Sequence = %d, want %d", i, wantAll[i].name, msg.Sequence, i+1)
		}
	}
}

func TestSteerRouteClosedQueueRejectsWith409(t *testing.T) {
	closedQueue := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		options.Steer.CloseMessages()
		close(closedQueue)
		<-release
		return session.RunResult{}, nil
	})
	resolver := &fakeResolver{resolved: ResolvedSession{Reference: "canonical-steer-closed", Runner: runner}}
	handler := testHandler(t, resolver, Config{
		APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: 4096, RunStateRetention: time.Minute, SteerMaxPending: 2,
	})
	defer handler.Close()

	start := httptest.NewRequest(http.MethodPost, "/api/sessions/session-steer/run", strings.NewReader(`{"input":"hello"}`))
	start.Header.Set("Authorization", "Bearer "+testAPIToken)
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), start)
		close(done)
	}()
	select {
	case <-closedQueue:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for closed queue")
	}
	resp := postSteer(t, handler, `{"input":"late steer","client_message_id":"tok"}`)
	if resp.Code != http.StatusConflict {
		t.Fatalf("closed queue steer = %d %s, want 409", resp.Code, resp.Body.String())
	}
	close(release)
	<-done
}

func TestSteerAcceptedPayloadSequenceBoundaries(t *testing.T) {
	rawZero, err := json.Marshal(steerAcceptedPayload("web-1", session.SteerEnqueued{Pending: 2, Sequence: 0}))
	if err != nil {
		t.Fatal(err)
	}
	if string(rawZero) != `{"steer":{"pending":2,"turn_id":"web-1"}}` {
		t.Fatalf("zero sequence JSON = %s", rawZero)
	}

	rawMax, err := json.Marshal(steerAcceptedPayload("web-1", session.SteerEnqueued{Pending: 1, Sequence: session.MaxSteerSequence}))
	if err != nil {
		t.Fatal(err)
	}
	wantMax := fmt.Sprintf(`{"steer":{"pending":1,"sequence":%d,"turn_id":"web-1"}}`, session.MaxSteerSequence)
	if !bytes.Equal(rawMax, []byte(wantMax)) {
		t.Fatalf("max sequence JSON = %s, want %s", rawMax, wantMax)
	}
}
