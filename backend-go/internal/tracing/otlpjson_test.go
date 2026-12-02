package tracing

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"jad/backend-go/internal/sessionfs"
)

func lookupFrom(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestTracesURLPrecedence(t *testing.T) {
	for name, test := range map[string]struct {
		configured string
		env        map[string]string
		want       string
	}{
		"configured wins":       {"http://a:4318/", map[string]string{envTracesEndpoint: "http://b/v1/traces"}, "http://a:4318/v1/traces"},
		"traces variable as is": {"", map[string]string{envTracesEndpoint: "http://b:9/custom", envEndpoint: "http://c"}, "http://b:9/custom"},
		"general variable base": {"", map[string]string{envEndpoint: "https://c:4318/"}, "https://c:4318/v1/traces"},
		"default":               {"", nil, "http://localhost:4318/v1/traces"},
	} {
		if got := tracesURL(test.configured, lookupFrom(test.env)); got != test.want {
			t.Errorf("%s: %q, want %q", name, got, test.want)
		}
	}
}

func TestExporterHeadersFromTheEnvironment(t *testing.T) {
	exporter, err := newJSONExporter("http://collector", lookupFrom(map[string]string{
		envHeaders:       "x-team=core, authorization=Basic%20abc",
		envTracesHeaders: "x-team=traces",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if exporter.headers.Get("Authorization") != "Basic abc" || exporter.headers.Get("X-Team") != "traces" || exporter.headers.Get("Content-Type") != "application/json" {
		t.Fatalf("headers = %v", exporter.headers)
	}
	for _, bad := range []string{"novalue", "=x", "k=%zz"} {
		if _, err := newJSONExporter("http://collector", lookupFrom(map[string]string{envHeaders: bad})); err == nil {
			t.Errorf("headers %q: no error", bad)
		}
	}
	if _, err := newJSONExporter("", lookupFrom(map[string]string{envTracesEndpoint: "collector:4318"})); err == nil {
		t.Error("an endpoint without a scheme: no error")
	}
}

// collector is an OTLP/HTTP receiver that keeps each request body.
type collector struct {
	mu      sync.Mutex
	bodies  [][]byte
	headers []http.Header
	paths   []string
	status  int
}

func (c *collector) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	c.bodies, c.headers, c.paths = append(c.bodies, body), append(c.headers, r.Header.Clone()), append(c.paths, r.URL.Path)
	status := c.status
	c.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "quota exceeded")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, "{}")
}

func TestExporterPostsOTLPJSON(t *testing.T) {
	receiver := &collector{}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)
	settings := sessionfs.TracingSettings{Enabled: true, Endpoint: server.URL, ServiceName: "jad-test", SampleRatio: 1, ExportTimeoutMS: 5000, BatchTimeoutMS: 60_000, MaxQueueSize: 16}
	provider, err := NewProvider(settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	restore := Install(provider)
	ctx, run := StartRun(context.Background(), "local:demo", "dev/coder", "web-1", "")
	_, model := StartModelRequest(ctx, "gpt-x", 1)
	EndModelRequest(model, json.RawMessage(`{"response":{"id":"r","status":"completed","usage":{"input_tokens":12345678901,"output_tokens":2}}}`), nil)
	EndRun(run, "failed", errors.New("x"))
	// The batch timeout is a minute: only the shutdown flush sends the spans.
	if err := provider.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	restore()

	if len(receiver.bodies) != 1 || receiver.paths[0] != "/v1/traces" || receiver.headers[0].Get("Content-Type") != "application/json" {
		t.Fatalf("requests = %d, paths %v", len(receiver.bodies), receiver.paths)
	}
	var request struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []struct {
					Key   string `json:"key"`
					Value struct {
						StringValue string `json:"stringValue"`
					} `json:"value"`
				} `json:"attributes"`
			} `json:"resource"`
			ScopeSpans []struct {
				Scope struct {
					Name string `json:"name"`
				} `json:"scope"`
				Spans []struct {
					TraceID      string `json:"traceId"`
					SpanID       string `json:"spanId"`
					ParentSpanID string `json:"parentSpanId"`
					Name         string `json:"name"`
					Kind         int    `json:"kind"`
					Start        string `json:"startTimeUnixNano"`
					End          string `json:"endTimeUnixNano"`
					Attributes   []struct {
						Key   string                     `json:"key"`
						Value map[string]json.RawMessage `json:"value"`
					} `json:"attributes"`
					Status struct {
						Code    int    `json:"code"`
						Message string `json:"message"`
					} `json:"status"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if err := json.Unmarshal(receiver.bodies[0], &request); err != nil {
		t.Fatalf("body is not OTLP JSON: %v\n%s", err, receiver.bodies[0])
	}
	if len(request.ResourceSpans) != 1 || len(request.ResourceSpans[0].ScopeSpans) != 1 {
		t.Fatalf("grouping: %s", receiver.bodies[0])
	}
	service := ""
	for _, kv := range request.ResourceSpans[0].Resource.Attributes {
		if kv.Key == "service.name" {
			service = kv.Value.StringValue
		}
	}
	scope := request.ResourceSpans[0].ScopeSpans[0]
	if service != "jad-test" || scope.Scope.Name != instrumentationName || len(scope.Spans) != 2 {
		t.Fatalf("service %q, scope %q, spans %d", service, scope.Scope.Name, len(scope.Spans))
	}
	chat, root := scope.Spans[0], scope.Spans[1]
	if root.Name != "jad.run" || chat.Name != "chat gpt-x" {
		t.Fatalf("names %q %q", root.Name, chat.Name)
	}
	if len(root.TraceID) != 32 || len(root.SpanID) != 16 || chat.TraceID != root.TraceID || chat.ParentSpanID != root.SpanID || root.ParentSpanID != "" {
		t.Fatalf("ids: root %s/%s, chat %s/%s parent %s", root.TraceID, root.SpanID, chat.TraceID, chat.SpanID, chat.ParentSpanID)
	}
	if chat.Kind != 3 || root.Kind != 1 || root.Status.Code != 2 || chat.Status.Code != 0 || root.Start == "" || root.End < root.Start {
		t.Fatalf("kind/status/time: chat %d/%d, root %d/%d %s-%s", chat.Kind, chat.Status.Code, root.Kind, root.Status.Code, root.Start, root.End)
	}
	values := map[string]map[string]json.RawMessage{}
	for _, kv := range chat.Attributes {
		values[kv.Key] = kv.Value
	}
	// A 64-bit integer is a decimal string, so a large token count survives JSON numbers.
	if string(values["gen_ai.usage.input_tokens"]["intValue"]) != `"12345678901"` || string(values["jad.round"]["intValue"]) != `"1"` {
		t.Fatalf("integer attributes = %s %s", values["gen_ai.usage.input_tokens"]["intValue"], values["jad.round"]["intValue"])
	}
	if string(values["gen_ai.response.finish_reasons"]["arrayValue"]) != `{"values":[{"stringValue":"completed"}]}` {
		t.Fatalf("array attribute = %s", values["gen_ai.response.finish_reasons"]["arrayValue"])
	}
}

func TestExporterReportsARefusedExport(t *testing.T) {
	receiver := &collector{status: http.StatusTooManyRequests}
	server := httptest.NewServer(receiver)
	t.Cleanup(server.Close)
	exporter, err := newJSONExporter(server.URL, lookupFrom(nil))
	if err != nil {
		t.Fatal(err)
	}
	stub := tracetest.SpanStub{
		Name:        "x",
		SpanContext: trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}}),
		StartTime:   time.Unix(1, 0), EndTime: time.Unix(2, 0),
		Attributes: []attribute.KeyValue{attribute.Bool("b", true), attribute.Float64("f", 0.5), attribute.Int64Slice("i", []int64{1})},
		Status:     sdktrace.Status{Code: codes.Error, Description: "boom"},
	}
	err = exporter.ExportSpans(context.Background(), []sdktrace.ReadOnlySpan{stub.Snapshot()})
	if err == nil || !strings.Contains(err.Error(), "HTTP 429") || !strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("error = %v, want the status and the collector's answer", err)
	}
	if !strings.Contains(string(receiver.bodies[0]), `"traceId":"01000000000000000000000000000000"`) || !strings.Contains(string(receiver.bodies[0]), `"doubleValue":0.5`) {
		t.Fatalf("body = %s", receiver.bodies[0])
	}
	if err := exporter.ExportSpans(context.Background(), nil); err != nil || len(receiver.bodies) != 1 {
		t.Fatalf("an empty batch was sent: %v", err)
	}
}

// TestExportersDoNotFollowRedirects: a 3xx from the collector is a failed export, and the
// redirect target (which would get the OTLP headers and the payload) is never contacted.
func TestExportersDoNotFollowRedirects(t *testing.T) {
	target := &collector{}
	targetServer := httptest.NewServer(target)
	t.Cleanup(targetServer.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		http.Redirect(w, r, targetServer.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirector.Close)
	lookup := lookupFrom(map[string]string{envHeaders: "Authorization=Bearer top-secret"})

	spans, err := newJSONExporter(redirector.URL, lookup)
	if err != nil {
		t.Fatal(err)
	}
	stub := tracetest.SpanStub{
		Name:        "x",
		SpanContext: trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}}),
		StartTime:   time.Unix(1, 0), EndTime: time.Unix(2, 0),
	}
	err = spans.ExportSpans(context.Background(), []sdktrace.ReadOnlySpan{stub.Snapshot()})
	if err == nil || !strings.Contains(err.Error(), "HTTP 307") || strings.Contains(err.Error(), "top-secret") {
		t.Fatalf("span export error = %v, want the 307 and no header value", err)
	}

	settings := sessionfs.DefaultMetricsSettings()
	settings.Enabled, settings.Endpoint = true, redirector.URL
	metrics, err := newMetricsExporter(settings, lookup)
	if err != nil {
		t.Fatal(err)
	}
	recorder := newMetricsRecorder(settings, time.Now())
	restore := InstallMetrics(recorder)
	defer restore()
	_, run := StartRun(context.Background(), "s", "p", "t", "cli")
	EndRun(run, "completed", nil)
	err = metrics.export(context.Background(), recorder.snapshot("jad", time.Now()))
	if err == nil || !strings.Contains(err.Error(), "HTTP 307") || strings.Contains(err.Error(), "top-secret") {
		t.Fatalf("metrics export error = %v, want the 307 and no header value", err)
	}

	target.mu.Lock()
	defer target.mu.Unlock()
	if len(target.bodies) != 0 {
		t.Fatalf("the redirect target got %d requests, want 0", len(target.bodies))
	}
}

func answeringWith(t *testing.T, status int, body string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestExportersReportPartialSuccessRejections(t *testing.T) {
	stub := tracetest.SpanStub{Name: "x", SpanContext: trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}}), StartTime: time.Unix(1, 0), EndTime: time.Unix(2, 0)}
	spans := []sdktrace.ReadOnlySpan{stub.Snapshot()}
	metrics := otlpMetricsRequest{ResourceMetrics: []otlpResourceMetrics{{ScopeMetrics: []otlpScopeMetrics{{Metrics: []otlpMetric{{Name: "m"}}}}}}}
	partial := func(field, count, message string) string {
		quoted, _ := json.Marshal(message)
		return `{"partialSuccess":{"` + field + `":` + count + `,"errorMessage":` + string(quoted) + `}}`
	}
	longMessage := strings.Repeat("a", partialMessageBytes+44)
	multibyte := "a" + strings.Repeat("é", 200) // byte 256 is the second half of a rune
	cases := []struct {
		name      string
		body      string
		wantTrace string // the error text after "export 1 spans: ", or "" for success
		wantData  string // the error text after "export metrics: ", or "" for success
	}{
		{"empty body", "", "", ""},
		{"empty object", "{}", "", ""},
		{"not json", "not json", "", ""},
		{"empty partialSuccess", `{"partialSuccess":{}}`, "", ""},
		{"zero counts", `{"partialSuccess":{"rejectedSpans":"0","rejectedDataPoints":0}}`, "", ""},
		{"spans with message", partial("rejectedSpans", `"3"`, "too old"), "OTLP collector rejected 3 spans: too old", ""},
		{"data points with message", partial("rejectedDataPoints", "2", "bad"), "", "OTLP collector rejected 2 data points: bad"},
		{"no message", `{"partialSuccess":{"rejectedSpans":1,"rejectedDataPoints":"1"}}`, "OTLP collector rejected 1 spans", "OTLP collector rejected 1 data points"},
		{"blank message", partial("rejectedSpans", "4", "  \n"), "OTLP collector rejected 4 spans", ""},
		{"long message is capped", partial("rejectedSpans", "5", longMessage), "OTLP collector rejected 5 spans: " + longMessage[:partialMessageBytes], ""},
		{"cap keeps runes whole", partial("rejectedDataPoints", "6", multibyte), "", "OTLP collector rejected 6 data points: a" + strings.Repeat("é", 127)},
	}
	for _, c := range cases {
		url := answeringWith(t, http.StatusOK, c.body)
		traces, err := newJSONExporter(url, lookupFrom(nil))
		if err != nil {
			t.Fatal(err)
		}
		metric, err := newMetricsExporter(sessionfs.MetricsSettings{Endpoint: url}, lookupFrom(nil))
		if err != nil {
			t.Fatal(err)
		}
		check := func(name, prefix, want string, got error) {
			if want == "" {
				if got != nil {
					t.Errorf("%s, %s: error = %v, want success", c.name, name, got)
				}
				return
			}
			if got == nil || got.Error() != prefix+want {
				t.Errorf("%s, %s: error = %v, want %q", c.name, name, got, prefix+want)
			}
		}
		check("traces", "export 1 spans: ", c.wantTrace, traces.ExportSpans(context.Background(), spans))
		check("metrics", "export metrics: ", c.wantData, metric.export(context.Background(), metrics))
	}
}

func TestExporterEndpointErrorsHideCredentials(t *testing.T) {
	for _, endpoint := range []string{
		"ftp://user:secret@host/x", "user:secret@host", "http://user:secret@/x", "http://user:secret@host:bad",
		"ftp://secret@host/x", "ftp://host/x?token=secret", "ftp://host/x#secret",
	} {
		_, tracesErr := newJSONExporter(endpoint, lookupFrom(nil))
		_, metricsErr := newMetricsExporter(sessionfs.MetricsSettings{Endpoint: endpoint}, lookupFrom(nil))
		for _, err := range []error{tracesErr, metricsErr} {
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Errorf("endpoint %q: error = %v", endpoint, err)
			}
		}
	}
}

func TestExporterEndpointErrorsNameOnlySchemeHostAndPath(t *testing.T) {
	// pathAppended: the signal path lands in the path (no query or fragment to swallow it).
	cases := []struct {
		endpoint, shown string
		pathAppended    bool
	}{
		{"ftp://user:secret@host:99/x", "ftp://host:99/x", true},
		{"ftp://secret@host/x", "ftp://host/x", true},
		{"ftp://host/x?token=secret&a=b", "ftp://host/x", false},
		{"ftp://host/x#secret", "ftp://host/x", false},
		{"ftp://host", "ftp://host", true},
		{"ftp://host/a%2Fb", "ftp://host/a%2Fb", true},
		{"user:secret@host", "(unparseable)", false},
	}
	for _, c := range cases {
		_, tracesErr := newJSONExporter(c.endpoint, lookupFrom(nil))
		_, metricsErr := newMetricsExporter(sessionfs.MetricsSettings{Endpoint: c.endpoint}, lookupFrom(nil))
		suffix := func(path string) string {
			if !c.pathAppended {
				return ""
			}
			return path
		}
		wantTraces := `the OTLP traces endpoint "` + c.shown + suffix(tracesPath) + `" is not an http(s) URL`
		wantMetrics := `server.metrics: the OTLP metrics endpoint "` + c.shown + suffix(metricsPath) + `" is not an http(s) URL`
		if tracesErr == nil || tracesErr.Error() != wantTraces {
			t.Errorf("traces endpoint %q: error = %v, want %q", c.endpoint, tracesErr, wantTraces)
		}
		if metricsErr == nil || metricsErr.Error() != wantMetrics {
			t.Errorf("metrics endpoint %q: error = %v, want %q", c.endpoint, metricsErr, wantMetrics)
		}
	}
}

// refusingAfter answers status with a flushed first chunk and holds the rest of the body
// until the test ends, like a collector that streams on after its refusal.
func refusingAfter(t *testing.T, status int, first string) string {
	t.Helper()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, first)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(release) }) // runs before server.Close, which waits for the handler
	return server.URL
}

func TestExportersAnswerARefusalWithoutWaitingForTheRestOfItsBody(t *testing.T) {
	stub := tracetest.SpanStub{Name: "x", SpanContext: trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}}), StartTime: time.Unix(1, 0), EndTime: time.Unix(2, 0)}
	spans := []sdktrace.ReadOnlySpan{stub.Snapshot()}
	metrics := otlpMetricsRequest{ResourceMetrics: []otlpResourceMetrics{{ScopeMetrics: []otlpScopeMetrics{{Metrics: []otlpMetric{{Name: "m"}}}}}}}
	first := strings.Repeat("x", errorBodyBytes)
	url := refusingAfter(t, http.StatusServiceUnavailable, first)
	traces, err := newJSONExporter(url, lookupFrom(nil))
	if err != nil {
		t.Fatal(err)
	}
	metric, err := newMetricsExporter(sessionfs.MetricsSettings{Endpoint: url}, lookupFrom(nil))
	if err != nil {
		t.Fatal(err)
	}
	exports := map[string]func(context.Context) error{
		"traces":  func(ctx context.Context) error { return traces.ExportSpans(ctx, spans) },
		"metrics": func(ctx context.Context) error { return metric.export(ctx, metrics) },
	}
	for name, export := range exports {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		done := make(chan error, 1)
		go func() { done <- export(ctx) }()
		select {
		case err := <-done:
			if err == nil || !strings.HasSuffix(err.Error(), "HTTP 503: "+first) {
				t.Errorf("%s: error = %v, want HTTP 503 with the %d answer bytes", name, err, errorBodyBytes)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the export still waits for the rest of a refusal's body", name)
		}
		cancel()
	}
}

func TestExportersCutARefusalAtARuneBoundary(t *testing.T) {
	stub := tracetest.SpanStub{Name: "x", SpanContext: trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{1}, SpanID: trace.SpanID{2}}), StartTime: time.Unix(1, 0), EndTime: time.Unix(2, 0)}
	spans := []sdktrace.ReadOnlySpan{stub.Snapshot()}
	metrics := otlpMetricsRequest{ResourceMetrics: []otlpResourceMetrics{{ScopeMetrics: []otlpScopeMetrics{{Metrics: []otlpMetric{{Name: "m"}}}}}}}
	cases := []struct{ name, body, want string }{
		{"two-byte rune cut after its first byte", strings.Repeat("a", errorBodyBytes-1) + "é", strings.Repeat("a", errorBodyBytes-1)},
		{"four-byte rune cut after three bytes", strings.Repeat("a", errorBodyBytes-3) + "😀", strings.Repeat("a", errorBodyBytes-3)},
		{"rune ending at the cut is kept", strings.Repeat("a", errorBodyBytes-2) + "é", strings.Repeat("a", errorBodyBytes-2) + "é"},
		{"short answer is unchanged", " é \n", "é"},
	}
	for _, c := range cases {
		url := answeringWith(t, http.StatusBadRequest, c.body)
		traces, err := newJSONExporter(url, lookupFrom(nil))
		if err != nil {
			t.Fatal(err)
		}
		metric, err := newMetricsExporter(sessionfs.MetricsSettings{Endpoint: url}, lookupFrom(nil))
		if err != nil {
			t.Fatal(err)
		}
		for name, got := range map[string]error{
			"traces":  traces.ExportSpans(context.Background(), spans),
			"metrics": metric.export(context.Background(), metrics),
		} {
			if got == nil || !strings.HasSuffix(got.Error(), "HTTP 400: "+c.want) || !utf8.ValidString(got.Error()) {
				t.Errorf("%s, %s: error = %q, want it to end with %q as valid UTF-8", c.name, name, got, c.want)
			}
		}
	}
}

func TestTruncateAnswerCutsAtARuneBoundary(t *testing.T) {
	long := strings.Repeat("a", errorBodyBytes-1) + "é" + "tail"
	if got := truncateAnswer([]byte(long)); got != strings.Repeat("a", errorBodyBytes-1) {
		t.Errorf("truncateAnswer(long) = %d bytes, want the %d bytes before the split rune", len(got), errorBodyBytes-1)
	}
	if got := truncateAnswer([]byte("\xff\xfe ok")); got != "\xff\xfe ok" {
		t.Errorf("invalid bytes inside the text were changed: %q", got)
	}
}
