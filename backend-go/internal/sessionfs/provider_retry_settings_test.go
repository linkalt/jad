package sessionfs

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestNormalizeProviderRetryMidStreamRetries(t *testing.T) {
	const message = "session.json: provider_retry.mid_stream_retries must be a safe integer between 0 and 10"
	cases := []struct {
		name    string
		raw     string
		want    int64
		wantErr string
	}{
		{name: "absent node keeps it off", raw: "", want: 0},
		{name: "absent key keeps it off", raw: `{"max_retries": 3}`, want: 0},
		{name: "zero", raw: `{"mid_stream_retries": 0}`, want: 0},
		{name: "one", raw: `{"mid_stream_retries": 1}`, want: 1},
		{name: "upper bound", raw: `{"mid_stream_retries": 10}`, want: 10},
		{name: "above the upper bound", raw: `{"mid_stream_retries": 11}`, wantErr: message},
		{name: "negative", raw: `{"mid_stream_retries": -1}`, wantErr: message},
		{name: "fraction", raw: `{"mid_stream_retries": 1.5}`, wantErr: message},
		{name: "string", raw: `{"mid_stream_retries": "1"}`, wantErr: message},
		{name: "boolean", raw: `{"mid_stream_retries": true}`, wantErr: message},
		{name: "null value does not pick a default", raw: `{"mid_stream_retries": null}`, wantErr: message},
		{name: "unknown key", raw: `{"mid_stream_retry": 1}`, wantErr: "provider_retry.mid_stream_retry is not supported"},
		// The keys checked first keep their messages: a document wrong in both fails on them.
		{name: "earlier key fails first", raw: `{"max_retries": 11, "mid_stream_retries": 11}`, wantErr: "provider_retry.max_retries must be a safe integer between 0 and 10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeProviderRetrySettings(json.RawMessage(tc.raw), "session.json")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.MidStreamRetries != tc.want {
				t.Fatalf("mid_stream_retries = %d, want %d", got.MidStreamRetries, tc.want)
			}
		})
	}
}

func TestNormalizeProviderRetryListsMidStreamRetriesAsSupported(t *testing.T) {
	_, err := normalizeProviderRetrySettings(json.RawMessage(`{"retries": 3}`), "session.json")
	want := "provider_retry.retries is not supported; supported keys are initial_delay_ms, max_delay_ms, max_retries, mid_stream_retries"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

// The schema's provider_retry keys, bounds and defaults are the loader's.
func TestProviderRetrySchemaMatchesTheLoader(t *testing.T) {
	data, err := os.ReadFile("../../../sample/schemes/settings/setting.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	type bound struct {
		Type    string `json:"type"`
		Minimum int64  `json:"minimum"`
		Maximum int64  `json:"maximum"`
		Default int64  `json:"default"`
	}
	var schema struct {
		Properties struct {
			ProviderRetry struct {
				AdditionalProperties *bool            `json:"additionalProperties"`
				Properties           map[string]bound `json:"properties"`
			} `json:"provider_retry"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	node := schema.Properties.ProviderRetry
	if node.AdditionalProperties == nil || *node.AdditionalProperties {
		t.Error("provider_retry schema must refuse unknown keys")
	}
	want := map[string]bound{
		"max_retries":        {Type: "integer", Minimum: 0, Maximum: maxProviderRetryMaxRetries, Default: defaultProviderRetryMaxRetries},
		"initial_delay_ms":   {Type: "integer", Minimum: 1, Maximum: maxProviderRetryInitialDelayMS, Default: defaultProviderRetryInitialDelayMS},
		"max_delay_ms":       {Type: "integer", Minimum: 1, Maximum: maxProviderRetryMaxDelayMS, Default: defaultProviderRetryMaxDelayMS},
		"mid_stream_retries": {Type: "integer", Minimum: 0, Maximum: maxProviderRetryMidStreamRetries, Default: defaultProviderRetryMidStreamRetries},
	}
	if len(node.Properties) != len(want) || len(providerRetryKeys) != len(want) {
		t.Fatalf("schema keys = %v, loader keys = %v, want %d of each", node.Properties, providerRetryKeys, len(want))
	}
	for _, key := range providerRetryKeys {
		if got, ok := node.Properties[key]; !ok || got != want[key] {
			t.Errorf("provider_retry.%s schema = %+v, want %+v", key, got, want[key])
		}
	}
}
