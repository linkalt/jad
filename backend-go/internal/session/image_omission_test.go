package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/imagestore"
	"jad/backend-go/internal/openaiapi"
	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/transcript"
)

const suppliedOpenRouterImageRejectionBody = `{"message":"No endpoints found that support image input","code":404,"metadata":{"provider_name":null,"failed_routing_step":"Filter by Image Support"}}`

func tinyPNGDataURL(t *testing.T) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 16, 16))
	for y := 0; y < 16; y++ {
		for x := 0; x < 16; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(x * 15), G: uint8(y * 15), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func newLazyImageToolCatalog(t *testing.T, imageURL string, execCount *atomic.Int32) *tools.Catalog {
	t.Helper()
	schema := json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
	validator, err := tools.CompileSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	lazy := []tools.Tool{
		{
			Definition: tools.Definition{
				ID:          "mcp:betterwright:screenshot",
				Source:      "mcp",
				Server:      "betterwright",
				Name:        "mcp_betterwright_screenshot_0123456789",
				Description: "Capture a screenshot.",
				InputSchema: schema,
			},
			Validator: validator,
			ExecuteOutput: func(context.Context, map[string]any, tools.ExecutionContext) (json.RawMessage, error) {
				if execCount != nil {
					execCount.Add(1)
				}
				return json.Marshal([]map[string]any{
					{"type": "input_text", "text": "screenshot captured"},
					{"type": "input_image", "image_url": imageURL, "detail": "auto"},
				})
			},
		},
	}
	set := tools.NewLazySet([]string{"mcp:betterwright:screenshot"}, 256, nil)
	set.Bind(lazy)
	loadTool, err := native.NewLoadToolTool(set, 16)
	if err != nil {
		t.Fatal(err)
	}
	gated, ok := set.GateFor(lazy[0])
	if !ok {
		t.Fatal("lazy set did not gate mcp:betterwright:screenshot")
	}
	catalog, err := tools.NewCatalog([]tools.Tool{loadTool, gated})
	if err != nil {
		t.Fatal(err)
	}
	return catalog
}

func writeSSEEvents(w http.ResponseWriter, events []string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	for _, payload := range events {
		_, _ = fmt.Fprintf(w, "data: %s\n\n", payload)
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

func loadToolRunSSE(callID, target string) []string {
	item := fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":"load_tool","arguments":%q}`, callID, fmt.Sprintf(`{"run":%q,"arguments":{}}`, target))
	return []string{
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":%s}`, item),
		fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp-tool","status":"completed","usage":{"input_tokens":5},"output":[%s]}}`, item),
	}
}

func finalAnswerSSE(id, text string, inputTokens int) []string {
	item := fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}`, text)
	return []string{
		fmt.Sprintf(`{"type":"response.output_item.done","output_index":0,"item":%s}`, item),
		fmt.Sprintf(`{"type":"response.completed","response":{"id":%q,"status":"completed","usage":{"input_tokens":%d},"output":[%s]}}`, id, inputTokens, item),
	}
}

func TestLoadToolImageInputRejectionRetriesWithoutToolImages(t *testing.T) {
	imageURL := tinyPNGDataURL(t)
	var toolExecs atomic.Int32
	catalog := newLazyImageToolCatalog(t, imageURL, &toolExecs)

	var mu sync.Mutex
	var capturedRequests []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		reqNum := len(capturedRequests)
		capturedRequests = append(capturedRequests, string(raw))
		mu.Unlock()

		switch reqNum {
		case 0:
			writeSSEEvents(w, loadToolRunSSE("call-shot-1", "mcp:betterwright:screenshot"))
		case 1:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, suppliedOpenRouterImageRejectionBody)
		case 2:
			writeSSEEvents(w, finalAnswerSSE("resp-final", "done without image", 12))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()

	store, _, stagingDir := newTestStore(t, transcript.ResponseMetadataFull)
	imageDir := filepath.Join(t.TempDir(), "images")
	imageStore := imagestore.New(imagestore.Options{Dir: imageDir, MinBytes: 1, MaxFileBytes: 1 << 20, MaxTotalBytes: 4 << 20})
	client := openaiapi.NewClient(openaiapi.Config{APIKey: "test-key", BaseURL: server.URL + "/v1"})
	runner, err := NewRunner(store, client, ModelSettings{Model: "openrouter/baidu-ernie"})
	if err != nil {
		t.Fatal(err)
	}

	var turnsStarted, responsesCommitted int
	res, err := runner.Run(context.Background(), json.RawMessage(`"take screenshot"`), RunOptions{
		ToolCatalog:   catalog,
		MaxToolRounds: 4,
		ImageStore:    imageStore,
		OnTurnStarted: func(string) { turnsStarted++ },
		OnResponseCommitted: func(json.RawMessage, transcript.CommitResult) {
			responsesCommitted++
		},
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := finalAnswerText(res.Event); got != "done without image" {
		t.Fatalf("finalAnswerText = %q, want %q", got, "done without image")
	}
	if got := toolExecs.Load(); got != 1 {
		t.Fatalf("tool executions = %d, want 1", got)
	}
	if turnsStarted != 2 || responsesCommitted != 2 {
		t.Fatalf("turnsStarted=%d, responsesCommitted=%d, want 2, 2", turnsStarted, responsesCommitted)
	}

	mu.Lock()
	requests := append([]string(nil), capturedRequests...)
	mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("provider requests = %d, want 3", len(requests))
	}
	if !strings.Contains(requests[1], imageURL) || strings.Contains(requests[1], toolImageOmittedNotice) {
		t.Fatalf("request 1 must send the actual image URL without omission notice")
	}
	if strings.Contains(requests[2], `"input_image"`) || strings.Contains(requests[2], "base64,") {
		t.Fatalf("request 2 still contains an input_image or base64 data: %s", requests[2])
	}
	if !strings.Contains(requests[2], `"call_id":"call-shot-1"`) || !strings.Contains(requests[2], "screenshot captured") || !strings.Contains(requests[2], toolImageOmittedNotice) {
		t.Fatalf("request 2 missing preserved call_id/text/notice: %s", requests[2])
	}

	// Verify persisted transcript retains original stored-image ref and NO omission notice.
	history, err := store.ReadInputItems()
	if err != nil {
		t.Fatal(err)
	}
	joinedHistory := ""
	for _, item := range history {
		joinedHistory += string(item)
	}
	if strings.Contains(joinedHistory, toolImageOmittedNotice) {
		t.Fatalf("omission notice leaked into persisted history: %s", joinedHistory)
	}
	if !strings.Contains(joinedHistory, imagestore.RefPrefix) {
		t.Fatalf("persisted history lost original stored-image reference: %s", joinedHistory)
	}
	if !strings.Contains(joinedHistory, "screenshot captured") {
		t.Fatalf("persisted history lost tool text: %s", joinedHistory)
	}
	rawJournal, err := os.ReadFile(filepath.Join(filepath.Dir(stagingDir), "messages.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJournal), toolImageOmittedNotice) {
		t.Fatalf("omission notice leaked into messages.jsonl")
	}
}

func TestLoadToolImageAcceptedWithoutRewriteOrResend(t *testing.T) {
	imageURL := tinyPNGDataURL(t)
	var toolExecs atomic.Int32
	catalog := newLazyImageToolCatalog(t, imageURL, &toolExecs)

	var mu sync.Mutex
	var capturedRequests []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		reqNum := len(capturedRequests)
		capturedRequests = append(capturedRequests, string(raw))
		mu.Unlock()

		switch reqNum {
		case 0:
			writeSSEEvents(w, loadToolRunSSE("call-shot-ok", "mcp:betterwright:screenshot"))
		case 1:
			writeSSEEvents(w, finalAnswerSSE("resp-ok", "saw image", 10))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()

	store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
	client := openaiapi.NewClient(openaiapi.Config{APIKey: "test-key", BaseURL: server.URL + "/v1"})
	runner, err := NewRunner(store, client, ModelSettings{Model: "vision-model"})
	if err != nil {
		t.Fatal(err)
	}

	res, err := runner.Run(context.Background(), json.RawMessage(`"take screenshot"`), RunOptions{
		ToolCatalog:   catalog,
		MaxToolRounds: 4,
	})
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if got := finalAnswerText(res.Event); got != "saw image" {
		t.Fatalf("finalAnswerText = %q, want %q", got, "saw image")
	}
	if toolExecs.Load() != 1 || len(capturedRequests) != 2 {
		t.Fatalf("toolExecs=%d requests=%d, want 1, 2", toolExecs.Load(), len(capturedRequests))
	}
	if !strings.Contains(capturedRequests[1], imageURL) || strings.Contains(capturedRequests[1], toolImageOmittedNotice) {
		t.Fatalf("accepted image request should remain unmodified")
	}
}

func TestOmitToolOutputImages(t *testing.T) {
	t.Run("preserves order unknown fields integers files and structured text", func(t *testing.T) {
		raw := json.RawMessage(`{"model":"m","future":{"exact_integer":9007199254740993},"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"look at {\"type\":\"input_image\"}"}]},{"type":"function_call_output","call_id":"c1","custom_item_field":42,"output":[{"type":"input_text","text":"before"},{"type":"input_image","image_url":"data:image/png;base64,SECRET","detail":"auto"},{"type":"input_file","file_data":"AAAA","filename":"doc.pdf"},{"type":"input_image","image_url":"data:image/jpeg;base64,SECRET2"}]},{"type":"function_call_output","call_id":"c2","output":[{"type":"input_image","image_url":"data:image/png;base64,ONLY"}]},{"type":"function_call_output","call_id":"c3","output":"plain string output"}],"stream":true}`)
		original := append([]byte(nil), raw...)

		rewritten, omitted, changed, err := omitToolOutputImages(raw)
		if err != nil {
			t.Fatalf("omitToolOutputImages() error = %v", err)
		}
		if !changed || omitted != 3 {
			t.Fatalf("changed=%v omitted=%d, want true, 3", changed, omitted)
		}
		if !bytes.Equal(raw, original) {
			t.Fatal("input request slice was mutated")
		}
		out := string(rewritten)
		if strings.Contains(out, "SECRET") || strings.Contains(out, `"input_image"`) {
			t.Fatalf("rewritten request still contains image data/type: %s", out)
		}
		if !strings.Contains(out, `"exact_integer":9007199254740993`) || !strings.Contains(out, `"custom_item_field":42`) || !strings.Contains(out, `"filename":"doc.pdf"`) || !strings.Contains(out, `"plain string output"`) {
			t.Fatalf("rewritten request dropped preserved fields: %s", out)
		}

		// Verify in-place replacement positions.
		var parsed struct {
			Input []json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(rewritten, &parsed); err != nil {
			t.Fatal(err)
		}
		var c1 struct {
			Output []struct {
				Type     string `json:"type"`
				Text     string `json:"text"`
				Filename string `json:"filename"`
			} `json:"output"`
		}
		if err := json.Unmarshal(parsed.Input[1], &c1); err != nil {
			t.Fatal(err)
		}
		if len(c1.Output) != 4 || c1.Output[0].Text != "before" || c1.Output[1].Text != toolImageOmittedNotice || c1.Output[2].Filename != "doc.pdf" || c1.Output[3].Text != toolImageOmittedNotice {
			t.Fatalf("c1 output order/parts = %+v", c1.Output)
		}
		var c2 struct {
			Output []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"output"`
		}
		if err := json.Unmarshal(parsed.Input[2], &c2); err != nil {
			t.Fatal(err)
		}
		if len(c2.Output) != 1 || c2.Output[0].Type != "input_text" || c2.Output[0].Text != toolImageOmittedNotice {
			t.Fatalf("image-only output = %+v", c2.Output)
		}
	})

	t.Run("no images or quoted text only returns unchanged", func(t *testing.T) {
		cases := []string{
			`{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"{\"type\":\"input_image\"}"}]},{"type":"function_call_output","call_id":"c1","output":"{\"type\":\"input_image\"}"}]}`,
			`{"model":"m","input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"input_text","text":"{\"type\":\"input_image\"}"}]}]}`,
			`{"model":"m","input":"plain text input"}`,
			`{"model":"m"}`,
		}
		for _, raw := range cases {
			rewritten, omitted, changed, err := omitToolOutputImages(json.RawMessage(raw))
			if err != nil || changed || omitted != 0 || string(rewritten) != raw {
				t.Fatalf("raw=%s -> changed=%v omitted=%d err=%v", raw, changed, omitted, err)
			}
		}
	})

	t.Run("protects user and unsupported image locations", func(t *testing.T) {
		cases := []struct {
			name string
			raw  string
		}{
			{
				name: "user message image only",
				raw:  `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,USER"}]}]}`,
			},
			{
				name: "mixed user image and tool image",
				raw:  `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,USER"}]},{"type":"function_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"data:image/png;base64,TOOL"}]}]}`,
			},
			{
				name: "nested structured input_image inside tool part",
				raw:  `{"model":"m","input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"custom_block","nested":{"type":"input_image","image_url":"data:image/png;base64,NESTED"}}]}]}`,
			},
			{
				name: "custom_tool_call_output image is unsupported location",
				raw:  `{"model":"m","input":[{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"data:image/png;base64,CUSTOM"}]}]}`,
			},
		}
		for _, tc := range cases {
			rewritten, omitted, changed, err := omitToolOutputImages(json.RawMessage(tc.raw))
			if err != nil || changed || omitted != 0 || string(rewritten) != tc.raw {
				t.Fatalf("%s: expected unchanged, got changed=%v omitted=%d err=%v", tc.name, changed, omitted, err)
			}
		}
	})

	t.Run("batched runs and eager-shaped tool outputs share transform", func(t *testing.T) {
		raw := json.RawMessage(`{"model":"m","input":[{"type":"function_call_output","call_id":"call-batch","output":[{"type":"input_text","text":"1. mcp:betterwright:screenshot"},{"type":"input_text","text":"screenshot 1"},{"type":"input_image","image_url":"data:image/png;base64,BATCH1"},{"type":"input_text","text":"2. mcp:betterwright:other"},{"type":"input_image","image_url":"data:image/png;base64,BATCH2"}]},{"type":"function_call_output","call_id":"call-eager","output":[{"type":"input_image","image_url":"data:image/png;base64,EAGER"}]}]}`)
		rewritten, omitted, changed, err := omitToolOutputImages(raw)
		if err != nil || !changed || omitted != 3 {
			t.Fatalf("err=%v changed=%v omitted=%d, want nil, true, 3", err, changed, omitted)
		}
		out := string(rewritten)
		if strings.Contains(out, "BATCH1") || strings.Contains(out, "BATCH2") || strings.Contains(out, "EAGER") || strings.Contains(out, `"input_image"`) {
			t.Fatalf("rewritten batch/eager output still has image: %s", out)
		}
		if !strings.Contains(out, "1. mcp:betterwright:screenshot") || !strings.Contains(out, "2. mcp:betterwright:other") {
			t.Fatalf("rewritten batch output dropped headings: %s", out)
		}
	})

	t.Run("malformed request returns error", func(t *testing.T) {
		for _, raw := range []string{``, `[]`, `{bad`} {
			if _, _, _, err := omitToolOutputImages(json.RawMessage(raw)); err == nil {
				t.Fatalf("omitToolOutputImages(%q) succeeded, want error", raw)
			}
		}
	})
}

type testImageUnsupportedError struct {
	msg         string
	unsupported bool
}

func (e testImageUnsupportedError) Error() string               { return e.msg }
func (e testImageUnsupportedError) ImageInputUnsupported() bool { return e.unsupported }

type eventThenErrorStreamer struct {
	events   []responses.Event
	err      error
	requests []string
}

func (s *eventThenErrorStreamer) Stream(_ context.Context, request json.RawMessage, handle responses.EventHandler) error {
	s.requests = append(s.requests, string(request))
	for _, ev := range s.events {
		if err := handle(ev); err != nil {
			return err
		}
	}
	return s.err
}

func TestImageOmissionPersistsAcrossRunRoundsAndResetsOnNewRun(t *testing.T) {
	imageURL := tinyPNGDataURL(t)
	var toolExecs atomic.Int32
	catalog := newLazyImageToolCatalog(t, imageURL, &toolExecs)

	store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
	imageStore := imagestore.New(imagestore.Options{Dir: filepath.Join(t.TempDir(), "images"), MinBytes: 1, MaxFileBytes: 1 << 20, MaxTotalBytes: 4 << 20})

	callRound1 := `{"type":"function_call","call_id":"call-1","name":"load_tool","arguments":"{\"run\":\"mcp:betterwright:screenshot\",\"arguments\":{}}"}`
	callRound2 := `{"type":"function_call","call_id":"call-2","name":"load_tool","arguments":"{\"run\":\"mcp:betterwright:screenshot\",\"arguments\":{}}"}`
	toolRound := func(id, callJSON string) []responses.Event {
		return []responses.Event{
			{Type: "response.output_item.done", Raw: json.RawMessage(`{"type":"response.output_item.done","output_index":0,"item":` + callJSON + `}`)},
			{Type: "response.completed", Raw: json.RawMessage(`{"type":"response.completed","response":{"id":` + fmt.Sprintf("%q", id) + `,"status":"completed","output":[` + callJSON + `]}}`)},
		}
	}

	streamer := &scriptedStreamer{
		errs: []error{
			nil,
			testImageUnsupportedError{msg: "404 image unsupported", unsupported: true},
			nil,
			nil,
			nil,
		},
		rounds: [][]responses.Event{
			toolRound("r1", callRound1),
			nil,
			toolRound("r2", callRound2),
			finalAnswerRound("run1-done", 10),
		},
	}

	runner, err := NewRunner(store, streamer, ModelSettings{Model: "text-only"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := runner.Run(context.Background(), json.RawMessage(`"first run"`), RunOptions{
		ToolCatalog:   catalog,
		MaxToolRounds: 6,
		ImageStore:    imageStore,
	})
	if err != nil {
		t.Fatalf("first Run() error = %v", err)
	}
	if finalAnswerText(res.Event) != "run1-done" {
		t.Fatalf("first run answer = %q", finalAnswerText(res.Event))
	}
	if len(streamer.requests) != 4 || toolExecs.Load() != 2 {
		t.Fatalf("requests=%d toolExecs=%d, want 4, 2", len(streamer.requests), toolExecs.Load())
	}
	// Request 1 had image; request 2 omitted call-1's image; request 3 (round 2) proactively
	// omitted BOTH call-1's rehydrated image AND call-2's new image before hitting the provider.
	if !strings.Contains(streamer.requests[1], imageURL) {
		t.Fatal("request 1 should carry original image")
	}
	if strings.Contains(streamer.requests[2], imageURL) || strings.Count(streamer.requests[2], toolImageOmittedNotice) != 1 {
		t.Fatalf("request 2 omission mismatch: %s", streamer.requests[2])
	}
	if strings.Contains(streamer.requests[3], imageURL) || strings.Count(streamer.requests[3], toolImageOmittedNotice) != 2 {
		t.Fatalf("request 3 must proactively omit both old rehydrated and new tool images: %s", streamer.requests[3])
	}

	// A separate run on the same Runner must start in normal mode again and probe with real images.
	callRun2 := `{"type":"function_call","call_id":"call-3","name":"load_tool","arguments":"{\"run\":\"mcp:betterwright:screenshot\",\"arguments\":{}}"}`
	streamer2 := &scriptedStreamer{
		rounds: [][]responses.Event{
			toolRound("r3", callRun2),
			finalAnswerRound("run2-done", 10),
		},
	}
	runner2, err := NewRunner(store, streamer2, ModelSettings{Model: "vision-now"})
	if err != nil {
		t.Fatal(err)
	}
	res2, err := runner2.Run(context.Background(), json.RawMessage(`"second run"`), RunOptions{
		ToolCatalog:   catalog,
		MaxToolRounds: 4,
		ImageStore:    imageStore,
	})
	if err != nil || finalAnswerText(res2.Event) != "run2-done" {
		t.Fatalf("second run failed: res=%v err=%v", res2, err)
	}
	if !strings.Contains(streamer2.requests[1], imageURL) || strings.Contains(streamer2.requests[1], toolImageOmittedNotice) {
		t.Fatalf("new run must send normal image input again: %s", streamer2.requests[1])
	}
}

func TestImageOmissionInteractsSafelyWithOverflowRecovery(t *testing.T) {
	imageURL := tinyPNGDataURL(t)
	catalog := newLazyImageToolCatalog(t, imageURL, nil)
	callRound1 := `{"type":"function_call","call_id":"call-ov","name":"load_tool","arguments":"{\"run\":\"mcp:betterwright:screenshot\",\"arguments\":{}}"}`
	toolRound := []responses.Event{
		{Type: "response.output_item.done", Raw: json.RawMessage(`{"type":"response.output_item.done","output_index":0,"item":` + callRound1 + `}`)},
		{Type: "response.completed", Raw: json.RawMessage(`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[` + callRound1 + `]}}`)},
	}

	t.Run("image omission followed by overflow rebuild keeps omission active", func(t *testing.T) {
		store, journal, _ := newAutomaticCompactionStore(t, "")
		appendOlderCompactionTurn(t, store, journal)
		var compactions []overflowCall
		streamer := &scriptedStreamer{
			errs: []error{
				nil,
				testImageUnsupportedError{msg: "404 image unsupported", unsupported: true},
				errOverflow,
			},
			rounds: [][]responses.Event{
				toolRound,
				nil,
				nil,
				finalAnswerRound("after-both", 10),
			},
		}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.Run(context.Background(), json.RawMessage(`"new request"`), RunOptions{
			ToolCatalog:         catalog,
			MaxToolRounds:       4,
			AutomaticCompaction: overflowCompaction(true, 1, &compactions),
		})
		if err != nil || finalAnswerText(res.Event) != "after-both" {
			t.Fatalf("Run() err=%v text=%q", err, finalAnswerText(res.Event))
		}
		if len(streamer.requests) != 4 || len(compactions) != 1 || !compactions[0].compacted {
			t.Fatalf("requests=%d compactions=%+v", len(streamer.requests), compactions)
		}
		if strings.Contains(streamer.requests[3], imageURL) || !strings.Contains(streamer.requests[3], toolImageOmittedNotice) {
			t.Fatalf("overflow rebuild after image omission must still omit tool images: %s", streamer.requests[3])
		}
	})

	t.Run("overflow rebuild followed by image omission triggers once and succeeds", func(t *testing.T) {
		store, journal, _ := newAutomaticCompactionStore(t, "")
		appendOlderCompactionTurn(t, store, journal)
		var compactions []overflowCall
		streamer := &scriptedStreamer{
			errs: []error{
				nil,
				errOverflow,
				testImageUnsupportedError{msg: "404 image unsupported", unsupported: true},
			},
			rounds: [][]responses.Event{
				toolRound,
				nil,
				nil,
				finalAnswerRound("after-ov-then-img", 10),
			},
		}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "gpt-test"})
		if err != nil {
			t.Fatal(err)
		}
		res, err := runner.Run(context.Background(), json.RawMessage(`"new request"`), RunOptions{
			ToolCatalog:         catalog,
			MaxToolRounds:       4,
			AutomaticCompaction: overflowCompaction(true, 1, &compactions),
		})
		if err != nil || finalAnswerText(res.Event) != "after-ov-then-img" {
			t.Fatalf("Run() err=%v text=%q", err, finalAnswerText(res.Event))
		}
		if len(streamer.requests) != 4 || len(compactions) != 1 {
			t.Fatalf("requests=%d compactions=%+v", len(streamer.requests), compactions)
		}
		if !strings.Contains(streamer.requests[2], imageURL) {
			t.Fatal("overflow rebuild before image error should still contain original image")
		}
		if strings.Contains(streamer.requests[3], imageURL) || !strings.Contains(streamer.requests[3], toolImageOmittedNotice) {
			t.Fatalf("image omission retry after overflow rebuild failed to omit image: %s", streamer.requests[3])
		}
	})
}

func TestImageOmissionNegatives(t *testing.T) {
	imageURL := tinyPNGDataURL(t)
	callRound := func(callID string) []responses.Event {
		item := fmt.Sprintf(`{"type":"function_call","call_id":%q,"name":"load_tool","arguments":"{\"run\":\"mcp:betterwright:screenshot\",\"arguments\":{}}"}`, callID)
		return []responses.Event{
			{Type: "response.output_item.done", Raw: json.RawMessage(`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`)},
			{Type: "response.completed", Raw: json.RawMessage(`{"type":"response.completed","response":{"id":"r1","status":"completed","output":[` + item + `]}}`)},
		}
	}

	t.Run("user image or mixed images are not downgraded", func(t *testing.T) {
		catalog := newLazyImageToolCatalog(t, imageURL, nil)
		store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
		streamer := &scriptedStreamer{
			errs: []error{
				nil,
				testImageUnsupportedError{msg: "404 image unsupported", unsupported: true},
			},
			rounds: [][]responses.Event{callRound("c1")},
		}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "text-only"})
		if err != nil {
			t.Fatal(err)
		}
		userWithImage := json.RawMessage(fmt.Sprintf(`[{"type":"message","role":"user","content":[{"type":"input_text","text":"see"},{"type":"input_image","image_url":%q,"detail":"auto"}]}]`, imageURL))
		_, err = runner.Run(context.Background(), userWithImage, RunOptions{
			ToolCatalog:   catalog,
			MaxToolRounds: 4,
		})
		if err == nil || len(streamer.requests) != 2 {
			t.Fatalf("expected failure without retry when user image is present, got err=%v requests=%d", err, len(streamer.requests))
		}
	})

	t.Run("no retry without tool image", func(t *testing.T) {
		store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
		streamer := &scriptedStreamer{
			errs: []error{testImageUnsupportedError{msg: "404 image unsupported", unsupported: true}},
		}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "text-only"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = runner.Run(context.Background(), json.RawMessage(`"hello"`), RunOptions{})
		if err == nil || len(streamer.requests) != 1 {
			t.Fatalf("expected single request failure, got err=%v requests=%d", err, len(streamer.requests))
		}
	})

	t.Run("any-event guard blocks retry after response.created", func(t *testing.T) {
		catalog := newLazyImageToolCatalog(t, imageURL, nil)
		store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		server.Close()

		// Round 0 succeeds via scriptedStreamer? Use a composite streamer: round 0 returns tool call, round 1 emits response.created then fails with ImageInputUnsupported.
		var calls int
		streamer := &funcStreamer{fn: func(_ context.Context, _ json.RawMessage, handle responses.EventHandler) error {
			calls++
			if calls == 1 {
				for _, ev := range callRound("c1") {
					if err := handle(ev); err != nil && !errors.Is(err, errTerminalResponseCommitted) {
						return err
					}
				}
				return nil
			}
			_ = handle(responses.Event{Type: "response.created", Raw: json.RawMessage(`{"type":"response.created","response":{"id":"r2"}}`)})
			return testImageUnsupportedError{msg: "404 after event", unsupported: true}
		}}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "text-only"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = runner.Run(context.Background(), json.RawMessage(`"go"`), RunOptions{ToolCatalog: catalog, MaxToolRounds: 4})
		if err == nil || calls != 2 {
			t.Fatalf("expected no retry after provider event delivered, err=%v calls=%d", err, calls)
		}
	})

	t.Run("in-stream response.failed event is not retried", func(t *testing.T) {
		catalog := newLazyImageToolCatalog(t, imageURL, nil)
		store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
		var calls int
		streamer := &funcStreamer{fn: func(_ context.Context, _ json.RawMessage, handle responses.EventHandler) error {
			calls++
			if calls == 1 {
				for _, ev := range callRound("c1") {
					if err := handle(ev); err != nil && !errors.Is(err, errTerminalResponseCommitted) {
						return err
					}
				}
				return nil
			}
			return handle(responses.Event{
				Type: "response.failed",
				Raw:  json.RawMessage(`{"type":"response.failed","response":{"id":"r2","status":"failed","error":{"code":"404","message":"No endpoints found that support image input"}}}`),
			})
		}}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "text-only"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = runner.Run(context.Background(), json.RawMessage(`"go"`), RunOptions{ToolCatalog: catalog, MaxToolRounds: 4})
		var failed *ResponseFailedError
		if !errors.As(err, &failed) || calls != 2 {
			t.Fatalf("expected ResponseFailedError without retry, err=%v calls=%d", err, calls)
		}
	})

	t.Run("canceled and deadline errors do not retry", func(t *testing.T) {
		for _, errVal := range []error{
			fmt.Errorf("wrapped: %w", context.Canceled),
			fmt.Errorf("wrapped: %w", context.DeadlineExceeded),
		} {
			store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
			runner, err := NewRunner(store, &scriptedStreamer{}, ModelSettings{Model: "text-only"})
			if err != nil {
				t.Fatal(err)
			}
			if runner.imageInputRetryAllowed(context.Background(), errVal, RunResult{}) {
				t.Fatalf("expected false for %v", errVal)
			}
			canceledCtx, cancel := context.WithCancel(context.Background())
			cancel()
			if runner.imageInputRetryAllowed(canceledCtx, testImageUnsupportedError{msg: "404", unsupported: true}, RunResult{}) {
				t.Fatal("expected false for canceled ctx")
			}
		}
	})

	t.Run("second rejection after downgrade does not loop", func(t *testing.T) {
		catalog := newLazyImageToolCatalog(t, imageURL, nil)
		store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
		streamer := &scriptedStreamer{
			errs: []error{
				nil,
				testImageUnsupportedError{msg: "first 404", unsupported: true},
				testImageUnsupportedError{msg: "second 404", unsupported: true},
			},
			rounds: [][]responses.Event{callRound("c1")},
		}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "text-only"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = runner.Run(context.Background(), json.RawMessage(`"go"`), RunOptions{ToolCatalog: catalog, MaxToolRounds: 4})
		if err == nil || !strings.Contains(err.Error(), "second 404") || len(streamer.requests) != 3 {
			t.Fatalf("expected second 404 propagated with 3 total requests, err=%v requests=%d", err, len(streamer.requests))
		}
	})

	t.Run("unrelated 404 or non-image errors do not retry", func(t *testing.T) {
		catalog := newLazyImageToolCatalog(t, imageURL, nil)
		for _, errVal := range []error{
			testImageUnsupportedError{msg: "unrelated 404", unsupported: false},
			errors.New("401 unauthorized"),
			errors.New("429 rate limited"),
		} {
			store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
			streamer := &scriptedStreamer{
				errs:   []error{nil, errVal},
				rounds: [][]responses.Event{callRound("c1")},
			}
			runner, err := NewRunner(store, streamer, ModelSettings{Model: "text-only"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = runner.Run(context.Background(), json.RawMessage(`"go"`), RunOptions{ToolCatalog: catalog, MaxToolRounds: 4})
			if err == nil || !errors.Is(err, errVal) || len(streamer.requests) != 2 {
				t.Fatalf("err=%v requests=%d, want %v with 2 requests", err, len(streamer.requests), errVal)
			}
		}
	})

	t.Run("steering user image during active omission mode leaves request unchanged", func(t *testing.T) {
		catalog := newLazyImageToolCatalog(t, imageURL, nil)
		store, _, _ := newTestStore(t, transcript.ResponseMetadataFull)
		steer := NewSteerQueue(4)
		var calls int
		var requests []string
		streamer := &funcStreamer{fn: func(_ context.Context, req json.RawMessage, handle responses.EventHandler) error {
			calls++
			requests = append(requests, string(req))
			switch calls {
			case 1:
				for _, ev := range callRound("c1") {
					if err := handle(ev); err != nil && !errors.Is(err, errTerminalResponseCommitted) {
						return err
					}
				}
				return nil
			case 2:
				return testImageUnsupportedError{msg: "404 image unsupported", unsupported: true}
			case 3:
				// Simulate steering message with a user image arriving before round 2.
				steerMsg := json.RawMessage(fmt.Sprintf(`{"type":"message","role":"user","content":[{"type":"input_text","text":"user attachment"},{"type":"input_image","image_url":%q,"detail":"auto"}]}`, imageURL))
				if _, err := steer.Push(steerMsg); err != nil {
					t.Fatal(err)
				}
				for _, ev := range callRound("c2") {
					if err := handle(ev); err != nil && !errors.Is(err, errTerminalResponseCommitted) {
						return err
					}
				}
				return nil
			case 4:
				return testImageUnsupportedError{msg: "404 user image rejected", unsupported: true}
			default:
				return errors.New("unexpected call")
			}
		}}
		runner, err := NewRunner(store, streamer, ModelSettings{Model: "text-only"})
		if err != nil {
			t.Fatal(err)
		}
		_, err = runner.Run(context.Background(), json.RawMessage(`"go"`), RunOptions{
			ToolCatalog:   catalog,
			MaxToolRounds: 6,
			Steer:         steer,
		})
		if err == nil || !strings.Contains(err.Error(), "404 user image rejected") || calls != 4 {
			t.Fatalf("expected user-image request to stay unchanged and fail without retry, err=%v calls=%d", err, calls)
		}
		if !strings.Contains(requests[3], imageURL) || strings.Contains(requests[3], toolImageOmittedNotice) {
			t.Fatalf("request with steered user image must remain completely unchanged: %s", requests[3])
		}
	})
}

type funcStreamer struct {
	fn func(context.Context, json.RawMessage, responses.EventHandler) error
}

func (f *funcStreamer) Stream(ctx context.Context, request json.RawMessage, handle responses.EventHandler) error {
	return f.fn(ctx, request, handle)
}
