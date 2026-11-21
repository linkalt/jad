package openaiapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestStreamPreservesRawRequestAndResponseEvents(t *testing.T) {
	requestFutureValue := json.RawMessage(`{"exact_integer":9007199254740993}`)
	type requestCapture struct {
		fields map[string]json.RawMessage
		err    error
	}
	requestSeen := make(chan requestCapture, 1)

	outputItemEvent := `{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}","future_item_field":"preserved"},"future_event_field":{"exact_integer":9007199254740993}}`
	completedEvent := `{"type":"response.completed","response":{"id":"resp_1","status":"completed","model":"test-model","output":[{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{}","future_output_field":"preserved"}],"future_response_field":"preserved"},"future_event_field":"preserved"}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture := requestCapture{}
		if r.Method != http.MethodPost {
			capture.err = fmt.Errorf("method = %q, want POST", r.Method)
			requestSeen <- capture
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path != "/v1/responses" {
			capture.err = fmt.Errorf("path = %q, want /v1/responses", r.URL.Path)
			requestSeen <- capture
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-api-key" {
			capture.err = fmt.Errorf("Authorization = %q, want Bearer test-api-key", got)
			requestSeen <- capture
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&capture.fields); err != nil {
			capture.err = fmt.Errorf("decode request body: %w", err)
			requestSeen <- capture
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requestSeen <- capture

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, payload := range []string{outputItemEvent, completedEvent, "[DONE]"} {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	client := NewClient(Config{APIKey: "test-api-key", BaseURL: server.URL + "/v1"})
	request := json.RawMessage(`{"model":"test-model","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}],"future_request_option":{"exact_integer":9007199254740993}}`)

	var events []Event
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := client.Stream(ctx, request, func(event Event) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	captured := <-requestSeen
	if captured.err != nil {
		t.Fatal(captured.err)
	}

	if got := string(captured.fields["model"]); got != `"test-model"` {
		t.Errorf("request model = %s, want %q", got, "test-model")
	}
	if got, want := string(captured.fields["future_request_option"]), string(requestFutureValue); got != want {
		t.Errorf("future request field = %s, want %s", got, want)
	}
	if got := string(captured.fields["stream"]); got != "true" {
		t.Errorf("request stream = %s, want true", got)
	}

	if len(events) != 2 {
		t.Fatalf("received %d events, want 2", len(events))
	}
	wantEvents := []Event{
		{Type: "response.output_item.done", Raw: json.RawMessage(outputItemEvent)},
		{Type: "response.completed", Raw: json.RawMessage(completedEvent)},
	}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("events differ from original SSE payloads\n got: %#v\nwant: %#v", events, wantEvents)
	}
	for _, event := range events {
		if !json.Valid(event.Raw) {
			t.Errorf("event %q is not valid JSON: %s", event.Type, event.Raw)
		}
	}
}

func TestStreamRejectsNonObjectRequestBeforeNetwork(t *testing.T) {
	client := NewClient(Config{APIKey: "test-api-key", BaseURL: "http://127.0.0.1:1/v1"})
	for _, request := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`[]`), json.RawMessage(`{not-json}`)} {
		err := client.Stream(context.Background(), request, func(Event) error { return nil })
		if err == nil {
			t.Errorf("Stream(%s) succeeded, want request validation error", request)
			continue
		}
		if strings.Contains(err.Error(), "connection refused") {
			t.Errorf("Stream(%s) made a network request before validation: %v", request, err)
		}
	}
}

func TestStreamPropagatesHandlerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	client := NewClient(Config{APIKey: "test-api-key", BaseURL: server.URL + "/v1"})
	wantErr := fmt.Errorf("consumer stopped")
	err := client.Stream(context.Background(), json.RawMessage(`{"model":"test-model","input":"hello"}`), func(Event) error {
		return wantErr
	})
	if err == nil || !strings.Contains(err.Error(), wantErr.Error()) {
		t.Fatalf("Stream() error = %v, want wrapped %q", err, wantErr)
	}
}

// failingServer answers every request with the given status and body.
func failingServer(t *testing.T, status int, contentType, body string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	return NewClient(Config{APIKey: "test-api-key", BaseURL: server.URL + "/v1"})
}

func streamError(t *testing.T, client *Client) error {
	t.Helper()
	err := client.Stream(context.Background(), json.RawMessage(`{"model":"m","input":"hi"}`), func(Event) error { return nil })
	if err == nil {
		t.Fatal("Stream() succeeded, want an error")
	}
	return err
}

func TestStreamErrorCarriesABodyThatIsNotInTheOpenAIShape(t *testing.T) {
	cases := []struct {
		name, contentType, body, want string
	}{
		{"detail object", "application/json", `{"detail":"Store must be set to false"}`, `{"detail":"Store must be set to false"}`},
		{"pretty detail object", "application/json", "{\n  \"detail\": \"Store must be set to false\"\n}\n", `{"detail":"Store must be set to false"}`},
		{"plain text", "text/plain", "upstream gateway says no\n", "upstream gateway says no"},
		{"html", "text/html", "<html>Forbidden</html>", "<html>Forbidden</html>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := streamError(t, failingServer(t, http.StatusBadRequest, tc.contentType, tc.body))
			if !strings.HasSuffix(err.Error(), "400 Bad Request "+tc.want) {
				t.Errorf("error = %q, want it to end with %q", err.Error(), "400 Bad Request "+tc.want)
			}
			var status *StatusError
			if !errors.As(err, &status) || status.ProviderStatus() != http.StatusBadRequest {
				t.Errorf("errors.As(StatusError) = %v, status %v, want 400", status != nil, status)
			}
			if statusOf(err) != http.StatusBadRequest {
				t.Errorf("statusOf = %d, want 400: the SDK error must stay reachable", statusOf(err))
			}
		})
	}
}

func TestStreamErrorInTheOpenAIShapeIsNotChanged(t *testing.T) {
	body := `{"error":{"message":"Bad model","type":"invalid_request_error","param":null,"code":"model_not_found"}}`
	err := streamError(t, failingServer(t, http.StatusBadRequest, "application/json", body))
	got := err.Error()
	if !strings.HasSuffix(got, `"code":"model_not_found"}`) || strings.Count(got, "Bad model") != 1 {
		t.Errorf("error = %q, want the SDK's text with the error object once", got)
	}
}

func TestStreamErrorWithAnEmptyBodyStaysAsBefore(t *testing.T) {
	err := streamError(t, failingServer(t, http.StatusBadRequest, "", ""))
	if got := strings.TrimRight(err.Error(), " "); !strings.HasSuffix(got, "400 Bad Request") || strings.Contains(got, "{") {
		t.Errorf("error = %q, want the SDK text with no body added", err.Error())
	}
}

func TestStreamErrorNormalizesNonObjectErrorField(t *testing.T) {
	cases := []struct {
		name         string
		status       int
		body         string
		wantContains []string
	}{
		{
			name:         "string error",
			status:       http.StatusBadRequest,
			body:         `{"error":"string error message"}`,
			wantContains: []string{"string error message"},
		},
		{
			name:         "string error with sibling fields",
			status:       http.StatusBadGateway,
			body:         `{"error":"upstream overloaded","code":503}`,
			wantContains: []string{"upstream overloaded"},
		},
		{
			name:         "number error",
			status:       http.StatusBadRequest,
			body:         `{"error":123}`,
			wantContains: []string{"123"},
		},
		{
			name:         "bool error",
			status:       http.StatusBadRequest,
			body:         `{"error":true}`,
			wantContains: []string{"true"},
		},
		{
			name:         "null error",
			status:       http.StatusBadRequest,
			body:         `{"error":null}`,
			wantContains: []string{"null"},
		},
		{
			name:         "array error",
			status:       http.StatusBadRequest,
			body:         `{"error":["bad"]}`,
			wantContains: []string{`[\"bad\"]`},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := failingServer(t, tc.status, "application/json", tc.body)
			// Avoid unnecessary SDK retry waits on 502 while keeping StatusCode checks intact.
			client.retry = &RetryConfig{MaxRetries: 0}
			err := streamError(t, client)
			if strings.Contains(err.Error(), "cannot unmarshal") {
				t.Fatalf("error leaked raw unmarshal failure: %v", err)
			}
			var status *StatusError
			if !errors.As(err, &status) || status.ProviderStatus() != tc.status {
				t.Fatalf("StatusError = %v (status=%v), want %d", err, status, tc.status)
			}
			if got := statusOf(err); got != tc.status {
				t.Fatalf("statusOf(err) = %d, want %d (*openai.Error must be reachable)", got, tc.status)
			}
			for _, want := range tc.wantContains {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err.Error() = %q, want substring %q", err.Error(), want)
				}
			}
			if tc.name == "string error with sibling fields" {
				// Verify sibling fields remain intact after middleware normalization.
				var fields map[string]json.RawMessage
				if unmarshalErr := json.Unmarshal(normalizeErrorJSON([]byte(tc.body)), &fields); unmarshalErr != nil {
					t.Fatal(unmarshalErr)
				}
				if got := string(fields["code"]); got != "503" {
					t.Errorf("sibling code field = %q, want 503", got)
				}
			}
		})
	}
}

func TestNewClientIgnoresOpenAIEnvironmentExceptAPIKey(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:1/leaked")
	t.Setenv("OPENAI_ORG_ID", "org-leak")
	t.Setenv("OPENAI_PROJECT_ID", "proj-leak")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Leak: yes")
	t.Setenv("OPENAI_API_KEY", "env-key")

	type seen struct {
		url    string
		header http.Header
	}
	var got seen
	capture := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = seen{url: r.URL.String(), header: r.Header.Clone()}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	check := func(t *testing.T, wantURL string) {
		t.Helper()
		if got.url != wantURL {
			t.Errorf("url = %q, want %q", got.url, wantURL)
		}
		for _, name := range []string{"OpenAI-Organization", "OpenAI-Project", "X-Leak"} {
			if v := got.header.Get(name); v != "" {
				t.Errorf("header %s = %q leaked from the environment", name, v)
			}
		}
		if auth := got.header.Get("Authorization"); auth != "Bearer env-key" {
			t.Errorf("Authorization = %q, want the OPENAI_API_KEY fallback", auth)
		}
	}

	t.Run("default base url", func(t *testing.T) {
		got = seen{}
		client := NewClient(Config{HTTPClient: capture})
		_ = client.Stream(context.Background(), json.RawMessage(`{"model":"m"}`), func(Event) error { return nil })
		check(t, "https://api.openai.com/v1/responses")
	})
	t.Run("explicit base url", func(t *testing.T) {
		got = seen{}
		client := NewClient(Config{HTTPClient: capture, BaseURL: "http://provider.test/v1"})
		_ = client.Stream(context.Background(), json.RawMessage(`{"model":"m"}`), func(Event) error { return nil })
		check(t, "http://provider.test/v1/responses")
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
