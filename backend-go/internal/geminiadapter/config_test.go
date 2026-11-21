package geminiadapter

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const schemaPath = "../../../sample/schemes/models/gemini-interactions.schema.json"

func TestParseConfigAbsentAndNullAreTheDefaults(t *testing.T) {
	for _, raw := range []string{"", "null", "  null  ", " \n ", "{}", " { } "} {
		config, err := ParseConfig(json.RawMessage(raw), "")
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if want := DefaultConfig(); !reflect.DeepEqual(*config, want) {
			t.Errorf("%q: got %+v, want %+v", raw, *config, want)
		}
	}
	config, err := ParseConfig(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := config.InteractionsURL(); got != "https://generativelanguage.googleapis.com/v1beta/interactions" {
		t.Errorf("InteractionsURL = %q", got)
	}
	if DefaultAPIKeyEnv != "GEMINI_API_KEY" {
		t.Errorf("DefaultAPIKeyEnv = %q", DefaultAPIKeyEnv)
	}
}

func TestDefaultConfigMapsAreIndependent(t *testing.T) {
	first := DefaultConfig()
	first.ExtraHeaders["X-A"] = "1"
	first.ExtraBody["labels"] = json.RawMessage(`{}`)
	second := DefaultConfig()
	if len(second.ExtraHeaders) != 0 || len(second.ExtraBody) != 0 {
		t.Fatalf("defaults share maps: %+v", second)
	}
	parsed, err := ParseConfig(nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.ExtraHeaders) != 0 || len(parsed.ExtraBody) != 0 {
		t.Fatalf("parsed defaults share maps: %+v", parsed)
	}
}

func TestParseConfigBaseURL(t *testing.T) {
	cases := map[string]string{
		"https://generativelanguage.googleapis.com/v1beta/": "https://generativelanguage.googleapis.com/v1beta",
		"https://proxy.example/google/v1alpha//":            "https://proxy.example/google/v1alpha",
		"https://proxy.example":                             "https://proxy.example",
		"http://127.0.0.1:8080/v1beta":                      "http://127.0.0.1:8080/v1beta",
	}
	for base, want := range cases {
		config, err := ParseConfig(nil, base)
		if err != nil {
			t.Errorf("%s: %v", base, err)
			continue
		}
		if config.BaseURL != want || config.InteractionsURL() != want+"/interactions" {
			t.Errorf("%s: BaseURL %q, InteractionsURL %q", base, config.BaseURL, config.InteractionsURL())
		}
	}
}

func TestParseConfigRefusesUnsafeBaseURLs(t *testing.T) {
	cases := map[string]string{
		"ftp://example.com/v1beta":                 "http or https",
		"example.com/v1beta":                       "http or https",
		"https://":                                 "host",
		"https:///v1beta":                          "host",
		"https://:443/v1beta":                      "host",
		"https:secret-opaque":                      "host",
		"https://user:secret-pass@example.com/v1":  "user info",
		"https://secret-user@example.com/v1":       "user info",
		"https://example.com/v1?key=secret-query":  "query",
		"https://example.com/v1?":                  "query",
		"https://example.com/v1#secret-fragment":   "fragment",
		"https://example.com/v1#":                  "fragment",
		"https://example.com/v1\x7fsecret-control": "valid URL",
	}
	for base, want := range cases {
		_, err := ParseConfig(nil, base)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want an error with %q", base, err, want)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: error quotes the URL: %v", base, err)
		}
	}
}

func TestParseConfigBounds(t *testing.T) {
	keys := map[string]int64{
		"request_timeout_ms": MaxRequestTimeoutMS, "max_request_bytes": MaxByteLimit,
		"max_event_bytes": MaxByteLimit, "max_response_bytes": MaxByteLimit,
	}
	read := func(c *Config, key string) int64 {
		switch key {
		case "request_timeout_ms":
			return int64(c.RequestTimeoutMS)
		case "max_request_bytes":
			return c.MaxRequestBytes
		case "max_event_bytes":
			return c.MaxEventBytes
		}
		return c.MaxResponseBytes
	}
	for key, limit := range keys {
		for _, value := range []int64{1, limit} {
			raw, _ := json.Marshal(map[string]int64{key: value})
			config, err := ParseConfig(raw, "")
			if err != nil {
				t.Errorf("%s=%d: %v", key, value, err)
				continue
			}
			if got := read(config, key); got != value {
				t.Errorf("%s=%d: got %d", key, value, got)
			}
		}
		for _, value := range []string{"0", "-1", jsonInt(limit + 1), "1.5", "1e3", `"10"`, "null", "true", "[]", "99999999999999999999"} {
			_, err := ParseConfig(json.RawMessage(`{"`+key+`":`+value+`}`), "")
			if err == nil || !strings.HasPrefix(err.Error(), key+" must be") {
				t.Errorf("%s=%s: got %v", key, value, err)
			}
		}
	}
}

func jsonInt(n int64) string {
	data, _ := json.Marshal(n)
	return string(data)
}

func TestParseConfigRefusesMalformedSettings(t *testing.T) {
	cases := map[string]string{
		`[]`:                                 "must be a JSON object",
		`"x"`:                                "must be a JSON object",
		`1`:                                  "must be a JSON object",
		`{"bogus":1}`:                        `unknown field "bogus"`,
		`{"base_url":"https://example.com"}`: `unknown field "base_url"`,
		`{"api_key_env":"KEY"}`:              `unknown field "api_key_env"`,
		`{"headers":{}}`:                     `unknown field "headers"`,
		`{"Extra_Headers":{}}`:               `unknown field "Extra_Headers"`,
		`{} {}`:                              "trailing data",
		`{"request_timeout_ms":1`:            "parse",
		`{"request_timeout_ms":1,"request_timeout_ms":2}`: `duplicate field "request_timeout_ms"`,
		`{"extra_headers":null}`:                          "extra_headers must be a JSON object",
		`{"extra_headers":[]}`:                            "extra_headers must be a JSON object",
		`{"extra_headers":"X-A: 1"}`:                      "extra_headers must be a JSON object",
		`{"extra_headers":{"X-A":null}}`:                  "the value of X-A must be a string",
		`{"extra_headers":{"X-A":1}}`:                     "the value of X-A must be a string",
		`{"extra_headers":{"X-A":{"v":"1"}}}`:             "the value of X-A must be a string",
		`{"extra_headers":{"X-A":"1","X-A":"2"}}`:         `extra_headers: duplicate field "X-A"`,
		`{"extra_headers":{"bad name":"x"}}`:              `"bad name" is not an HTTP header name`,
		`{"extra_headers":{"":"x"}}`:                      `"" is not an HTTP header name`,
		`{"extra_headers":{"X-é":"x"}}`:                   "is not an HTTP header name",
		`{"extra_headers":{"X-A":"1","x-a":"2"}}`:         "x-a duplicates X-A",
		`{"extra_body":null}`:                             "extra_body must be a JSON object",
		`{"extra_body":["labels"]}`:                       "extra_body must be a JSON object",
		`{"extra_body":{"":1}}`:                           "extra_body: a field name is empty",
		`{"extra_body":{"labels":{},"labels":{}}}`:        `extra_body: duplicate field "labels"`,
	}
	for raw, want := range cases {
		_, err := ParseConfig(json.RawMessage(raw), "")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want an error with %q", raw, err, want)
		}
	}
}

func TestParseConfigRefusesReservedHeadersInAnyCase(t *testing.T) {
	for _, name := range reservedHeaders {
		for _, spelled := range []string{name, strings.ToUpper(name), mixedCase(name)} {
			raw, _ := json.Marshal(map[string]map[string]string{"extra_headers": {spelled: "secret-value"}})
			_, err := ParseConfig(raw, "")
			if err == nil || err.Error() != "extra_headers: "+spelled+" is set by the adapter" {
				t.Errorf("%s: got %v", spelled, err)
			}
		}
	}
	for _, name := range []string{"authorization", "proxy-authorization", "x-goog-api-key", "host", "accept", "content-type", "content-length", "transfer-encoding", "connection"} {
		if !isReservedHeader(mixedCase(name)) {
			t.Errorf("%s is not reserved", name)
		}
	}
}

func mixedCase(name string) string {
	out := []byte(name)
	for i := range out {
		if i%2 == 0 {
			out[i] = strings.ToUpper(string(out[i]))[0]
		}
	}
	return string(out)
}

func TestParseConfigRefusesHeaderControlCharactersWithoutQuotingValues(t *testing.T) {
	for _, value := range []string{"secret\r\nX-Injected: 1", "secret\n", "secret\x00", "secret\x1f", "secret\x7f"} {
		raw, _ := json.Marshal(map[string]map[string]string{"extra_headers": {"X-Token": value}})
		_, err := ParseConfig(raw, "")
		if err == nil || err.Error() != "extra_headers: the value of X-Token has a control character" {
			t.Errorf("%q: got %v", value, err)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: error quotes the value", value)
		}
	}
}

func TestParseConfigErrorsAreDeterministic(t *testing.T) {
	raw := json.RawMessage(`{"extra_headers":{"Z-A":"1","z-a":"2","Y-B":"1","y-b":"2","Host":"x"},"extra_body":{"model":"m","input":"i"},"zz":1,"aa":2}`)
	_, first := ParseConfig(raw, "")
	if first == nil {
		t.Fatal("accepted")
	}
	for range 50 {
		if _, err := ParseConfig(raw, ""); err == nil || err.Error() != first.Error() {
			t.Fatalf("error changed: %v then %v", first, err)
		}
	}
	if first.Error() != `unknown field "aa"` {
		t.Errorf("first error = %v", first)
	}
	_, err := ParseConfig(json.RawMessage(`{"extra_headers":{"Z-A":"1","z-a":"2","Y-B":"1","y-b":"2"}}`), "")
	if err == nil || err.Error() != "extra_headers: y-b duplicates Y-B (HTTP header names are case-insensitive)" {
		t.Errorf("header error = %v", err)
	}
	_, err = ParseConfig(json.RawMessage(`{"extra_body":{"tools":[],"model":"m","input":"i"}}`), "")
	if err == nil || err.Error() != "extra_body: input is set by the adapter" {
		t.Errorf("body error = %v", err)
	}
}

func TestParseConfigRefusesEveryReservedBodyField(t *testing.T) {
	required := []string{"model", "input", "system_instruction", "tools", "generation_config", "response_format", "response_mime_type", "response_modalities", "stream", "store", "background", "previous_interaction_id", "continuation_token", "agent", "agent_config", "environment", "webhook_config", "cached_content", "cache_control"}
	for _, name := range required {
		if !isReservedBodyField(name) {
			t.Errorf("%s is not reserved", name)
		}
	}
	for _, name := range reservedBodyFields {
		for _, value := range []string{`null`, `false`, `{}`} {
			_, err := ParseConfig(json.RawMessage(`{"extra_body":{"`+name+`":`+value+`}}`), "")
			if err == nil || err.Error() != "extra_body: "+name+" is set by the adapter" {
				t.Errorf("%s=%s: got %v", name, value, err)
			}
		}
	}
}

func TestParseConfigKeepsStaticExtrasAsWritten(t *testing.T) {
	raw := json.RawMessage(`{
	  "extra_headers": {"X-Goog-User-Project": "project-1", "X-Trace": "a\tb é"},
	  "extra_body": {
	    "safety_settings": [{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "BLOCK_NONE"}],
	    "labels": {"team": "jad", "nested": {"deep": [1, 2.50, null]}},
	    "service_tier": "flex",
	    "Model": "not the reserved lowercase key"
	  },
	  "request_timeout_ms": 1234, "max_request_bytes": 10, "max_event_bytes": 20, "max_response_bytes": 30
	}`)
	config, err := ParseConfig(raw, "https://proxy.example/v1beta/")
	if err != nil {
		t.Fatal(err)
	}
	wantHeaders := map[string]string{"X-Goog-User-Project": "project-1", "X-Trace": "a\tb é"}
	if !reflect.DeepEqual(config.ExtraHeaders, wantHeaders) {
		t.Errorf("headers = %v", config.ExtraHeaders)
	}
	wantBody := map[string]string{
		"safety_settings": `[{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "BLOCK_NONE"}]`,
		"labels":          `{"team": "jad", "nested": {"deep": [1, 2.50, null]}}`,
		"service_tier":    `"flex"`,
		"Model":           `"not the reserved lowercase key"`,
	}
	if len(config.ExtraBody) != len(wantBody) {
		t.Fatalf("body = %v", config.ExtraBody)
	}
	for key, want := range wantBody {
		if got := string(config.ExtraBody[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	if config.RequestTimeoutMS != 1234 || config.MaxRequestBytes != 10 || config.MaxEventBytes != 20 || config.MaxResponseBytes != 30 {
		t.Errorf("limits = %+v", config)
	}
	if config.BaseURL != "https://proxy.example/v1beta" {
		t.Errorf("BaseURL = %q", config.BaseURL)
	}
}

type schemaNode struct {
	Type                 any                   `json:"type"`
	AdditionalProperties json.RawMessage       `json:"additionalProperties"`
	Properties           map[string]schemaNode `json:"properties"`
	Default              any                   `json:"default"`
	Minimum              any                   `json:"minimum"`
	Maximum              any                   `json:"maximum"`
	PropertyNames        struct {
		Pattern string `json:"pattern"`
		Not     struct {
			Pattern string   `json:"pattern"`
			Enum    []string `json:"enum"`
		} `json:"not"`
	} `json:"propertyNames"`
}

func TestSchemaMatchesTheConfig(t *testing.T) {
	data, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	var schema schemaNode
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	// The root admits exactly a closed object or null (null means the defaults).
	if !reflect.DeepEqual(schema.Type, []any{"object", "null"}) || string(schema.AdditionalProperties) != "false" {
		t.Fatalf("the settings must be a closed object or null, got type %v", schema.Type)
	}
	defaults := DefaultConfig()
	want := map[string]struct {
		kind     string
		def, max any
	}{
		"extra_headers":      {"object", map[string]any{}, nil},
		"extra_body":         {"object", map[string]any{}, nil},
		"request_timeout_ms": {"integer", float64(defaults.RequestTimeoutMS), float64(MaxRequestTimeoutMS)},
		"max_request_bytes":  {"integer", float64(defaults.MaxRequestBytes), float64(MaxByteLimit)},
		"max_event_bytes":    {"integer", float64(defaults.MaxEventBytes), float64(MaxByteLimit)},
		"max_response_bytes": {"integer", float64(defaults.MaxResponseBytes), float64(MaxByteLimit)},
	}
	if len(schema.Properties) != len(want) {
		t.Fatalf("schema keys = %d, loader keys = %d", len(schema.Properties), len(want))
	}
	for key, expect := range want {
		node, ok := schema.Properties[key]
		if !ok {
			t.Errorf("%s missing from the schema", key)
			continue
		}
		if node.Type != expect.kind || !reflect.DeepEqual(node.Default, expect.def) || !reflect.DeepEqual(node.Maximum, expect.max) {
			t.Errorf("%s: schema %s default %v maximum %v, loader %s %v %v", key, node.Type, node.Default, node.Maximum, expect.kind, expect.def, expect.max)
		}
		if expect.kind == "integer" && node.Minimum != float64(1) {
			t.Errorf("%s: schema minimum %v, loader 1", key, node.Minimum)
		}
		// Every key is accepted by the loader with its schema default.
		raw, _ := json.Marshal(map[string]any{key: node.Default})
		if _, err := ParseConfig(raw, ""); err != nil {
			t.Errorf("%s: loader refuses the schema default: %v", key, err)
		}
	}
	if got := schema.Properties["extra_body"].PropertyNames.Not.Enum; !reflect.DeepEqual(got, reservedBodyFields) {
		t.Errorf("schema reserved body fields %v, loader %v", got, reservedBodyFields)
	}
	if got, want := schema.Properties["extra_headers"].PropertyNames.Not.Pattern, reservedHeaderPattern(); got != want {
		t.Errorf("schema reserved header pattern\n%s\nloader\n%s", got, want)
	}
}

// reservedHeaderPattern spells reservedHeaders as a case-insensitive pattern without
// regex flags, the way the schema writes it.
func reservedHeaderPattern() string {
	names := make([]string, len(reservedHeaders))
	for i, name := range reservedHeaders {
		var b strings.Builder
		for _, r := range name {
			if r >= 'a' && r <= 'z' {
				b.WriteString("[" + strings.ToUpper(string(r)) + string(r) + "]")
			} else {
				b.WriteRune(r)
			}
		}
		names[i] = b.String()
	}
	return "^(" + strings.Join(names, "|") + ")$"
}

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	file, err := os.Open(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	document, err := jsonschema.UnmarshalJSON(file)
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("gemini-interactions.schema.json", document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("gemini-interactions.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// TestSchemaAndLoaderAgree runs the same documents through the schema and ParseConfig.
// The cases the schema cannot express (case-insensitive duplicate header names, a
// duplicate JSON key and integral non-integer literals) are refused by the loader only.
func TestSchemaAndLoaderAgree(t *testing.T) {
	schema := compileSchema(t)
	check := func(text string) error {
		instance, err := jsonschema.UnmarshalJSON(strings.NewReader(text))
		if err != nil {
			t.Fatal(err)
		}
		return schema.Validate(instance)
	}
	valid := []string{
		`null`, `{}`,
		`{"extra_headers":{"X-Goog-User-Project":"p","X-Tab":"a\tb"},"extra_body":{"safety_settings":[],"labels":{"a":"b"},"service_tier":"flex"}}`,
		`{"request_timeout_ms":1,"max_request_bytes":1073741824,"max_event_bytes":1,"max_response_bytes":1073741824}`,
	}
	for _, text := range valid {
		if err := check(text); err != nil {
			t.Errorf("schema refuses %s: %v", text, err)
		}
		config, err := ParseConfig(json.RawMessage(text), "")
		if err != nil {
			t.Errorf("loader refuses %s: %v", text, err)
		} else if text == `null` && !reflect.DeepEqual(*config, DefaultConfig()) {
			t.Errorf("loader reads null as %+v, want the defaults", *config)
		}
	}
	invalid := []string{
		`1`, `"x"`, `true`, `[]`, `[{}]`,
		`{"bogus":1}`, `{"base_url":"https://x"}`,
		`{"request_timeout_ms":0}`, `{"request_timeout_ms":3600001}`, `{"request_timeout_ms":1.5}`, `{"request_timeout_ms":null}`,
		`{"max_request_bytes":0}`, `{"max_event_bytes":1073741825}`, `{"max_response_bytes":"1"}`,
		`{"extra_headers":null}`, `{"extra_headers":{"X-A":null}}`, `{"extra_headers":{"X-A":1}}`,
		`{"extra_headers":{"bad name":"x"}}`, `{"extra_headers":{"X-A":"a\nb"}}`, `{"extra_headers":{"X-A":"a\u0000"}}`,
		`{"extra_headers":{"X-A":"a\u007f"}}`, `{"extra_body":null}`, `{"extra_body":{"":1}}`,
	}
	for _, name := range reservedHeaders {
		invalid = append(invalid, `{"extra_headers":{"`+mixedCase(name)+`":"x"}}`, `{"extra_headers":{"`+strings.ToUpper(name)+`":"x"}}`)
	}
	for _, name := range reservedBodyFields {
		invalid = append(invalid, `{"extra_body":{"`+name+`":1}}`)
	}
	for _, text := range invalid {
		if check(text) == nil {
			t.Errorf("schema accepts %s", text)
		}
		if _, err := ParseConfig(json.RawMessage(text), ""); err == nil {
			t.Errorf("loader accepts %s", text)
		}
	}
	for _, text := range []string{`{"extra_headers":{"X-A":"1","x-a":"2"}}`, `{"max_event_bytes":1,"max_event_bytes":2}`, `{"max_event_bytes":1.0}`} {
		if err := check(text); err != nil {
			t.Errorf("schema refuses %s: %v", text, err)
		}
		if _, err := ParseConfig(json.RawMessage(text), ""); err == nil {
			t.Errorf("loader accepts %s", text)
		}
	}
}
