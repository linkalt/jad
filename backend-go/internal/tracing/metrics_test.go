package tracing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// pointsOf returns the data points of metric name in a pushed request, each as its
// attributes (key=value, sorted) and the point itself.
func pointsOf(t *testing.T, request otlpMetricsRequest, name string) map[string]any {
	t.Helper()
	points := map[string]any{}
	for _, metric := range request.ResourceMetrics[0].ScopeMetrics[0].Metrics {
		if metric.Name != name {
			continue
		}
		if metric.Sum != nil {
			for _, point := range metric.Sum.DataPoints {
				points[attributeKey(point.Attributes)] = point
			}
		}
		if metric.Histogram != nil {
			for _, point := range metric.Histogram.DataPoints {
				points[attributeKey(point.Attributes)] = point
			}
		}
	}
	return points
}

func TestMetricsRecordRunsModelRequestsAndToolCalls(t *testing.T) {
	settings := sessionfs.DefaultMetricsSettings()
	recorder := newMetricsRecorder(settings, time.Now())
	restore := InstallMetrics(recorder)
	defer restore()

	ctx, run := StartRun(context.Background(), "session-1", "dev", "turn-1", "")
	_, model := StartModelRequest(ctx, "gpt-test", 0)
	EndModelRequest(model, json.RawMessage(`{"response":{"usage":{"input_tokens":300,"output_tokens":20}}}`), nil)
	_, failed := StartModelRequest(ctx, "gpt-test", 1)
	EndModelRequest(failed, nil, context.DeadlineExceeded)
	_, read := StartToolCall(ctx, json.RawMessage(`{"name":"read","call_id":"c1"}`))
	EndToolCallWithMeta(read, json.RawMessage(`{"type":"function_call_output","call_id":"c1","output":"{\"error\":\"not_found\"}\n"}`), &tools.ToolMeta{V: 1, Code: "not_found", Status: tools.StatusNotFound}, nil)
	_, bash := StartToolCall(ctx, json.RawMessage(`{"name":"bash","call_id":"c2"}`))
	EndToolCall(bash, nil, errors.New("boom"))
	_, mcp := StartToolCall(ctx, json.RawMessage(`{"name":"mcp__docs__search","call_id":"c3"}`))
	EndToolCall(mcp, json.RawMessage(`{"type":"function_call_output","call_id":"c3","output":"plain text"}`), nil)

	active := pointsOf(t, recorder.snapshot("jad", time.Now()), metricRunsActive)
	if point := active[""].(otlpNumberPoint); point.AsDouble != 1 {
		t.Fatalf("active runs during the run = %v", point.AsDouble)
	}
	EndRun(run, "completed", nil)
	_, scheduled := StartRun(context.Background(), "session-2", "", "turn-2", "trigger")
	EndRun(scheduled, "failed", errors.New("x"))

	request := recorder.snapshot("jad-test", time.Now())
	if attributes := request.ResourceMetrics[0].Resource.Attributes; *attributes[0].Value.StringValue != "jad-test" {
		t.Fatalf("resource = %+v", attributes)
	}
	runs := pointsOf(t, request, metricRuns)
	if len(runs) != 2 || runs["jad.run.source=web\x00jad.run.status=completed\x00"].(otlpNumberPoint).AsDouble != 1 || runs["jad.run.source=trigger\x00jad.run.status=failed\x00"] == nil {
		t.Fatalf("runs = %+v", runs)
	}
	if point := pointsOf(t, request, metricRunsActive)[""].(otlpNumberPoint); point.AsDouble != 0 {
		t.Fatalf("active runs after = %v", point.AsDouble)
	}
	if len(pointsOf(t, request, metricRunDuration)) != 2 {
		t.Fatal("run durations missing")
	}
	durations := pointsOf(t, request, metricModelDuration)
	if durations["error.type=deadline_exceeded\x00gen_ai.operation.name=chat\x00gen_ai.request.model=gpt-test\x00"] == nil || durations["gen_ai.operation.name=chat\x00gen_ai.request.model=gpt-test\x00"] == nil {
		t.Fatalf("model durations = %+v", durations)
	}
	tokens := pointsOf(t, request, metricTokenUsage)
	input := tokens["gen_ai.operation.name=chat\x00gen_ai.request.model=gpt-test\x00gen_ai.token.type=input\x00"].(otlpHistogramPoint)
	if input.Count != "1" || input.Sum != 300 || input.Min != 300 || input.Max != 300 || len(input.BucketCounts) != len(settings.TokenBuckets)+1 {
		t.Fatalf("input tokens = %+v", input)
	}
	// 300 tokens fall in the (256, 1024] bucket, the sixth.
	if input.BucketCounts[5] != "1" {
		t.Fatalf("input token buckets = %v", input.BucketCounts)
	}
	calls := pointsOf(t, request, metricToolCalls)
	for _, key := range []string{"gen_ai.tool.name=read\x00jad.tool.status=not_found\x00", "gen_ai.tool.name=bash\x00jad.tool.status=error\x00", "gen_ai.tool.name=mcp__docs__search\x00jad.tool.status=ok\x00"} {
		if calls[key] == nil {
			t.Errorf("tool calls miss %q: %v", key, calls)
		}
	}
	encoded, _ := json.Marshal(request)
	for _, private := range []string{"session-1", "turn-1", "dev", "no file"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("the metrics carry %q: %s", private, encoded)
		}
	}
}

func TestSetupMetricsPushesOverOTLPJSONAndAtShutdown(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	var headers []string
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, r.URL.Path+" "+string(body))
		headers = append(headers, r.Header.Get("Content-Type")+" "+r.Header.Get("X-Key"))
		mu.Unlock()
	}))
	defer collector.Close()
	t.Setenv(envMetricsHeaders, "X-Key=secret")
	settings := sessionfs.DefaultMetricsSettings()
	settings.Enabled, settings.Endpoint, settings.ExportIntervalMS, settings.ServiceName = true, collector.URL, 1000, "jad-metrics"
	shutdown, err := SetupMetrics(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	if meter.Load() == nil {
		t.Fatal("no recorder installed")
	}
	_, run := StartRun(context.Background(), "s", "p", "t", "cli")
	EndRun(run, "completed", nil)
	if err := ShutdownMetrics(shutdown, settings); err != nil {
		t.Fatal(err)
	}
	if meter.Load() != nil {
		t.Fatal("shutdown left the recorder installed")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) == 0 {
		t.Fatal("nothing was pushed")
	}
	last := bodies[len(bodies)-1]
	if !strings.HasPrefix(last, "/v1/metrics ") || !strings.Contains(last, `"name":"jad.runs"`) || !strings.Contains(last, `"stringValue":"jad-metrics"`) || !strings.Contains(last, `"aggregationTemporality":2`) || !strings.Contains(last, `"isMonotonic":true`) {
		t.Fatalf("push = %s", last)
	}
	if headers[len(headers)-1] != "application/json secret" {
		t.Fatalf("headers = %v", headers)
	}
}

func TestSetupMetricsDisabledInstallsNothing(t *testing.T) {
	shutdown, err := SetupMetrics(sessionfs.MetricsSettings{}, nil)
	if err != nil || meter.Load() != nil {
		t.Fatalf("disabled metrics: %v", err)
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := SetupMetrics(sessionfs.MetricsSettings{Enabled: true, Endpoint: "ftp://x"}, nil); err == nil {
		t.Fatal("a bad endpoint was accepted")
	}
}

func TestMetricsURLFollowsTheOTLPVariables(t *testing.T) {
	lookup := func(values map[string]string) func(string) string {
		return func(name string) string { return values[name] }
	}
	for _, tc := range []struct {
		configured string
		env        map[string]string
		want       string
	}{
		{"http://a:4318/", nil, "http://a:4318/v1/metrics"},
		{"", map[string]string{envMetricsEndpoint: "http://m/custom", envEndpoint: "http://b"}, "http://m/custom"},
		{"", map[string]string{envEndpoint: "http://b/"}, "http://b/v1/metrics"},
		{"", nil, "http://localhost:4318/v1/metrics"},
	} {
		if got := metricsURL(tc.configured, lookup(tc.env)); got != tc.want {
			t.Errorf("metricsURL(%q, %v) = %q, want %q", tc.configured, tc.env, got, tc.want)
		}
	}
}

func TestEndToolCallWithMetaStatus(t *testing.T) {
	wrapOutput := func(text string) json.RawMessage {
		raw, err := json.Marshal(struct {
			Type   string `json:"type"`
			CallID string `json:"call_id"`
			Output string `json:"output"`
		}{Type: "function_call_output", CallID: "c1", Output: text})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}

	cases := []struct {
		name   string
		meta   *tools.ToolMeta
		output json.RawMessage
		err    error
		want   string
	}{
		{
			name:   "known error meta with v2 head",
			meta:   &tools.ToolMeta{V: 1, OK: false, Status: tools.StatusError, Code: "x"},
			output: wrapOutput(`{"error":"x"}`),
			want:   "error",
		},
		{
			name:   "known not_found meta wins",
			meta:   &tools.ToolMeta{V: 1, OK: false, Status: tools.StatusNotFound},
			output: wrapOutput(`{"error":"x"}`),
			want:   "not_found",
		},
		{
			name:   "known ok meta beats a failed-looking head",
			meta:   &tools.ToolMeta{V: 1, OK: true},
			output: wrapOutput(`{"error":"x"}`),
			want:   "ok",
		},
		{
			name:   "known ok meta empty status",
			meta:   &tools.ToolMeta{V: 1, OK: true},
			output: wrapOutput("ok"),
			want:   "ok",
		},
		{
			name:   "known failed meta empty status",
			meta:   &tools.ToolMeta{V: 1, OK: false},
			output: wrapOutput("fail"),
			want:   "error",
		},
		{
			name:   "nil meta error head",
			output: wrapOutput(`{"error":"x"}`),
			want:   "error",
		},
		{
			name:   "nil meta nonzero exit",
			output: wrapOutput(`{"exit":1}`),
			want:   "error",
		},
		{
			name:   "nil meta signal",
			output: wrapOutput(`{"signal":"SIGKILL"}`),
			want:   "error",
		},
		{
			name:   "nil meta zero exit",
			output: wrapOutput(`{"exit":0}`),
			want:   "ok",
		},
		{
			name:   "nil meta empty object",
			output: wrapOutput(`{}`),
			want:   "ok",
		},
		{
			name:   "nil meta plain text",
			output: wrapOutput("plain text"),
			want:   "ok",
		},
		{
			name:   "nil meta v1 status header is not read",
			output: wrapOutput(`{"id":"c","status":"not_found","summary":"s"}`),
			want:   "ok",
		},
		{
			name:   "err non-nil",
			meta:   &tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
			output: wrapOutput(`{}`),
			err:    errors.New("boom"),
			want:   "error",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := newMetricsRecorder(sessionfs.DefaultMetricsSettings(), time.Now())
			restore := InstallMetrics(recorder)
			defer restore()

			ctx, run := StartRun(context.Background(), "s", "p", "t", "")
			_, span := StartToolCall(ctx, json.RawMessage(`{"name":"read","call_id":"c1"}`))
			EndToolCallWithMeta(span, tc.output, tc.meta, tc.err)
			EndRun(run, "completed", nil)

			calls := pointsOf(t, recorder.snapshot("jad-test", time.Now()), metricToolCalls)
			wantKey := "gen_ai.tool.name=read\x00jad.tool.status=" + tc.want + "\x00"
			if len(calls) != 1 || calls[wantKey] == nil {
				t.Fatalf("calls = %v, want single key %q", calls, wantKey)
			}
		})
	}
}

// toolCallPoints records one call of each tool with the recorder installed and returns the
// counts of jad.tool.calls and the counts of jad.tool.duration, by gen_ai.tool.name.
func toolCallPoints(t *testing.T, maxToolLabels int, names ...string) (calls, durations map[string]string) {
	t.Helper()
	settings := sessionfs.DefaultMetricsSettings()
	settings.MaxToolLabels = maxToolLabels
	recorder := newMetricsRecorder(settings, time.Now())
	restore := InstallMetrics(recorder)
	defer restore()
	for _, name := range names {
		_, span := StartToolCall(context.Background(), json.RawMessage(`{"name":"`+name+`","call_id":"c"}`))
		EndToolCall(span, json.RawMessage(`{"type":"function_call_output","call_id":"c","output":"ok"}`), nil)
	}
	request := recorder.snapshot("jad", time.Now())
	calls, durations = map[string]string{}, map[string]string{}
	for key, point := range pointsOf(t, request, metricToolCalls) {
		calls[toolLabelOf(key)] = formatCount(point.(otlpNumberPoint).AsDouble)
	}
	for key, point := range pointsOf(t, request, metricToolDuration) {
		durations[toolLabelOf(key)] = point.(otlpHistogramPoint).Count
	}
	return calls, durations
}

// toolLabelOf is the gen_ai.tool.name=<name> part of a point's attribute key, "" without one.
func toolLabelOf(key string) string {
	for _, part := range strings.Split(key, "\x00") {
		if strings.HasPrefix(part, "gen_ai.tool.name=") {
			return part
		}
	}
	return ""
}

func formatCount(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }

func TestMetricsCapToolLabelsFoldsTheRestIntoOther(t *testing.T) {
	// Tools a and b keep their label, however often they repeat; c and d fold into _other
	// on the counts and on the durations alike. An empty name takes no slot (it has no
	// label) and neither does a literal _other.
	calls, durations := toolCallPoints(t, 2, "", "_other", "a", "b", "a", "c", "b", "d", "c", "")
	wantCalls := map[string]string{"gen_ai.tool.name=a": "2", "gen_ai.tool.name=b": "2", "gen_ai.tool.name=_other": "4", "": "2"}
	wantDurations := map[string]string{"gen_ai.tool.name=a": "2", "gen_ai.tool.name=b": "2", "gen_ai.tool.name=_other": "4", "": "2"}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("tool calls = %v, want %v", calls, wantCalls)
	}
	if !reflect.DeepEqual(durations, wantDurations) {
		t.Errorf("tool durations = %v, want %v", durations, wantDurations)
	}
}

func TestMetricsToolLabelsWithoutACapKeepEveryName(t *testing.T) {
	names := make([]string, 300)
	for index := range names {
		names[index] = "tool" + strconv.Itoa(index)
	}
	for _, maxToolLabels := range []int{0, 300} {
		calls, durations := toolCallPoints(t, maxToolLabels, names...)
		if len(calls) != 300 || len(durations) != 300 || calls["gen_ai.tool.name=_other"] != "" {
			t.Errorf("max %d: %d call series, %d duration series", maxToolLabels, len(calls), len(durations))
		}
	}
	// One name over the cap folds.
	calls, _ := toolCallPoints(t, 299, names...)
	if len(calls) != 300 || calls["gen_ai.tool.name=_other"] != "1" {
		t.Errorf("max 299: calls = %d series, other = %q", len(calls), calls["gen_ai.tool.name=_other"])
	}
}

func TestMetricsRecordToolSkipsABrokenDuration(t *testing.T) {
	recorder := newMetricsRecorder(sessionfs.DefaultMetricsSettings(), time.Now())
	recorder.recordTool("a", "ok", math.NaN())
	recorder.recordTool("a", "ok", math.Inf(1))
	request := recorder.snapshot("jad", time.Now())
	if len(pointsOf(t, request, metricToolDuration)) != 0 || len(pointsOf(t, request, metricToolCalls)) != 1 {
		t.Fatalf("durations = %v, calls = %v", pointsOf(t, request, metricToolDuration), pointsOf(t, request, metricToolCalls))
	}
}

func TestMetricsCapToolLabelsUnderConcurrency(t *testing.T) {
	settings := sessionfs.DefaultMetricsSettings()
	settings.MaxToolLabels = 5
	recorder := newMetricsRecorder(settings, time.Now())
	var group sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for index := 0; index < 200; index++ {
				recorder.recordTool("tool"+strconv.Itoa(index%20), "ok", 0.1)
			}
		}()
	}
	group.Wait()
	request := recorder.snapshot("jad", time.Now())
	calls := pointsOf(t, request, metricToolCalls)
	var total float64
	for _, point := range calls {
		total += point.(otlpNumberPoint).AsDouble
	}
	if len(calls) != 6 || total != 1600 || calls["gen_ai.tool.name=_other\x00jad.tool.status=ok\x00"] == nil || len(recorder.seenTools) != 5 {
		t.Fatalf("calls = %d series, total %v, seen %d", len(calls), total, len(recorder.seenTools))
	}
	if durations := pointsOf(t, request, metricToolDuration); len(durations) != 6 {
		t.Fatalf("duration series = %d", len(durations))
	}
}

// TestSetupMetricsShutdownIsBoundedWhenAPeriodicPushHangs: the first periodic POST never
// answers; shutdown cancels it instead of waiting for export_timeout_ms, still sends the final
// push inside its budget and restores the previous recorder.
func TestSetupMetricsShutdownIsBoundedWhenAPeriodicPushHangs(t *testing.T) {
	var mu sync.Mutex
	requests := 0
	finals := make(chan string, 4)
	hung := make(chan struct{})
	release := make(chan struct{})
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests++
		first := requests == 1
		mu.Unlock()
		if first {
			close(hung)
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		finals <- string(body)
	}))
	defer collector.Close()
	defer close(release)
	settings := sessionfs.DefaultMetricsSettings()
	settings.Enabled, settings.Endpoint, settings.ExportIntervalMS, settings.ExportTimeoutMS = true, collector.URL, 20, 3000
	shutdown, err := SetupMetrics(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, run := StartRun(context.Background(), "s", "p", "t", "cli")
	EndRun(run, "completed", nil)
	select {
	case <-hung:
	case <-time.After(5 * time.Second):
		t.Fatal("the periodic push never started")
	}
	started := time.Now()
	err = ShutdownMetrics(shutdown, settings)
	elapsed := time.Since(started)
	if err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	if elapsed > time.Second {
		t.Fatalf("shutdown took %v with a 3s budget: it waited for the hung periodic push", elapsed)
	}
	select {
	case body := <-finals:
		if !strings.Contains(body, `"name":"jad.runs"`) {
			t.Fatalf("final push = %s", body)
		}
	default:
		t.Fatal("no final push arrived")
	}
	if meter.Load() != nil {
		t.Fatal("shutdown left the recorder installed")
	}
	// A second call is a no-op: the once guard holds and nothing is sent.
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("second shutdown: %v", err)
	}
}

// TestSetupMetricsShutdownRestoresWhenTheBudgetIsGone: an expired context fails the shutdown
// with that error, never hangs, and still takes the recorder off.
func TestSetupMetricsShutdownRestoresWhenTheBudgetIsGone(t *testing.T) {
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer collector.Close()
	settings := sessionfs.DefaultMetricsSettings()
	settings.Enabled, settings.Endpoint = true, collector.URL
	shutdown, err := SetupMetrics(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, run := StartRun(context.Background(), "s", "p", "t", "cli")
	EndRun(run, "completed", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := shutdown(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown with an expired context = %v, want context.Canceled", err)
	}
	if meter.Load() != nil {
		t.Fatal("the recorder is still installed")
	}
}
