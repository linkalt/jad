package geminiadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

const twoTools = `"tools":[{"type":"function","name":"a"},{"type":"function","name":"b"}]`

// wireField returns one top-level field of the request body, "" when absent.
func wireField(t *testing.T, got *Request, path ...string) string {
	t.Helper()
	var current json.RawMessage = got.Body
	for _, key := range path {
		var object map[string]json.RawMessage
		if err := json.Unmarshal(current, &object); err != nil {
			t.Fatalf("%s: %v", current, err)
		}
		next, ok := object[key]
		if !ok {
			return ""
		}
		current = next
	}
	return string(current)
}

func TestTranslateToolsMapsFlatFunctionDeclarations(t *testing.T) {
	for name, tc := range map[string]struct{ tool, want string }{
		"full":              {`{"type":"function","name":"f","description":"d","parameters":{"type":"object"},"strict":true}`, `{"type":"function","name":"f","description":"d","parameters":{"type":"object"}}`},
		"name only":         {`{"type":"function","name":"f"}`, `{"type":"function","name":"f"}`},
		"null parameters":   {`{"type":"function","name":"f","parameters":null,"strict":null,"description":null}`, `{"type":"function","name":"f"}`},
		"empty description": {`{"type":"function","name":"f","description":""}`, `{"type":"function","name":"f"}`},
		"empty schema":      {`{"type":"function","name":"f","parameters":{}}`, `{"type":"function","name":"f","parameters":{}}`},
		"strict false":      {`{"type":"function","name":"f","strict":false}`, `{"type":"function","name":"f"}`},
	} {
		t.Run(name, func(t *testing.T) {
			got := translate(t, defaultConfig(), `{"model":"m","input":"x","tools":[`+tc.tool+`]}`)
			if tools := wireField(t, got, "tools"); tools != "["+tc.want+"]" {
				t.Errorf("tools = %s", tools)
			}
		})
	}
}

func TestTranslateToolsRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		tools       string
		param       string
		unsupported bool
	}{
		"not array":        {`{}`, "tools", false},
		"null item":        {`[null]`, "tools[0]", false},
		"no type":          {`[{"name":"f"}]`, "tools[0].type", false},
		"web search":       {`[{"type":"web_search"}]`, "tools[0].type", true},
		"file search":      {`[{"type":"file_search","vector_store_ids":["v"]}]`, "tools[0].type", true},
		"mcp":              {`[{"type":"function","name":"a"},{"type":"mcp","server_label":"s"}]`, "tools[1].type", true},
		"custom":           {`[{"type":"custom","name":"c"}]`, "tools[0].type", true},
		"no name":          {`[{"type":"function"}]`, "tools[0].name", false},
		"number name":      {`[{"type":"function","name":1}]`, "tools[0].name", false},
		"description":      {`[{"type":"function","name":"f","description":5}]`, "tools[0].description", false},
		"strict":           {`[{"type":"function","name":"f","strict":"yes"}]`, "tools[0].strict", false},
		"parameters":       {`[{"type":"function","name":"f","parameters":[]}]`, "tools[0].parameters", false},
		"parameters text":  {`[{"type":"function","name":"f","parameters":"{}"}]`, "tools[0].parameters", false},
		"duplicate":        {`[{"type":"function","name":"f"},{"type":"function","name":"f"}]`, "tools[1].name", false},
		"extra field":      {`[{"type":"function","name":"f","defer_loading":true}]`, "tools[0].defer_loading", true},
		"nested duplicate": {`[{"type":"function","name":"f","name":"g"}]`, "tools[0]", false},
	} {
		t.Run(name, func(t *testing.T) {
			got := refused(t, defaultConfig(), `{"model":"m","input":"x","tools":`+tc.tools+`}`)
			if got.Param != tc.param || got.Unsupported != tc.unsupported {
				t.Errorf("got %+v, want %q unsupported=%v", got, tc.param, tc.unsupported)
			}
		})
	}
}

func TestTranslateToolChoice(t *testing.T) {
	for name, tc := range map[string]struct{ request, want string }{
		"auto":     {`"tool_choice":"auto"`, `"auto"`},
		"none":     {`"tool_choice":"none"`, `"none"`},
		"required": {`"tool_choice":"required"`, `"any"`},
		"named":    {`"tool_choice":{"type":"function","name":"b"}`, `{"allowed_tools":{"mode":"any","tools":["b"]}}`},
		"allowed required": {`"tool_choice":{"type":"allowed_tools","mode":"required","tools":[{"type":"function","name":"b"},{"type":"function","name":"a"}]}`,
			`{"allowed_tools":{"mode":"any","tools":["b","a"]}}`},
		"allowed auto": {`"tool_choice":{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"a"}]}`, `{"allowed_tools":{"mode":"auto","tools":["a"]}}`},
	} {
		t.Run(name, func(t *testing.T) {
			got := translate(t, defaultConfig(), `{"model":"m","input":"x",`+twoTools+`,`+tc.request+`}`)
			if choice := wireField(t, got, "generation_config", "tool_choice"); choice != tc.want {
				t.Errorf("tool_choice = %s, want %s", choice, tc.want)
			}
		})
	}
}

// A named choice must restrict selection to that one function, not merely prefer it.
func TestTranslateNamedToolChoiceRestrictsToOneFunction(t *testing.T) {
	got := translate(t, defaultConfig(), `{"model":"m","input":"x",`+twoTools+`,"tool_choice":{"type":"function","name":"a"}}`)
	var choice struct {
		AllowedTools struct {
			Mode  string   `json:"mode"`
			Tools []string `json:"tools"`
		} `json:"allowed_tools"`
	}
	if err := json.Unmarshal([]byte(wireField(t, got, "generation_config", "tool_choice")), &choice); err != nil {
		t.Fatal(err)
	}
	if choice.AllowedTools.Mode != "any" || len(choice.AllowedTools.Tools) != 1 || choice.AllowedTools.Tools[0] != "a" {
		t.Errorf("choice = %+v", choice)
	}
	if tools := wireField(t, got, "tools"); !strings.Contains(tools, `"b"`) {
		t.Errorf("the other function must stay declared: %s", tools)
	}
}

func TestTranslateToolChoiceWithoutTools(t *testing.T) {
	for _, choice := range []string{`"auto"`, `"none"`} {
		got := translate(t, defaultConfig(), `{"model":"m","input":"x","tool_choice":`+choice+`}`)
		if strings.Contains(string(got.Body), "tool_choice") || strings.Contains(string(got.Body), "generation_config") {
			t.Errorf("%s without tools was sent: %s", choice, got.Body)
		}
	}
	for _, choice := range []string{`"required"`, `{"type":"function","name":"a"}`,
		`{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"a"}]}`} {
		if got := refused(t, defaultConfig(), `{"model":"m","input":"x","tool_choice":`+choice+`}`); got.Unsupported || !strings.HasPrefix(got.Param, "tool_choice") {
			t.Errorf("%s: got %+v", choice, got)
		}
	}
}

func TestTranslateToolChoiceRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		choice      string
		param       string
		unsupported bool
	}{
		"unknown mode":       {`"sometimes"`, "tool_choice", false},
		"number":             {`5`, "tool_choice", false},
		"no type":            {`{"name":"a"}`, "tool_choice.type", false},
		"hosted":             {`{"type":"web_search"}`, "tool_choice.type", true},
		"file search":        {`{"type":"file_search"}`, "tool_choice.type", true},
		"undeclared":         {`{"type":"function","name":"zzz"}`, "tool_choice.name", false},
		"no name":            {`{"type":"function"}`, "tool_choice.name", false},
		"chat style":         {`{"type":"function","function":{"name":"a"}}`, "tool_choice.function", true},
		"allowed no mode":    {`{"type":"allowed_tools","tools":[{"type":"function","name":"a"}]}`, "tool_choice.mode", false},
		"allowed bad mode":   {`{"type":"allowed_tools","mode":"any","tools":[{"type":"function","name":"a"}]}`, "tool_choice.mode", false},
		"allowed empty":      {`{"type":"allowed_tools","mode":"auto","tools":[]}`, "tool_choice.tools", false},
		"allowed names":      {`{"type":"allowed_tools","mode":"auto","tools":["a"]}`, "tool_choice.tools[0]", false},
		"allowed hosted":     {`{"type":"allowed_tools","mode":"auto","tools":[{"type":"mcp","server_label":"s"}]}`, "tool_choice.tools[0].type", true},
		"allowed undeclared": {`{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"zzz"}]}`, "tool_choice.tools[0].name", false},
		"allowed extra":      {`{"type":"allowed_tools","mode":"auto","tools":[{"type":"function","name":"a","x":1}]}`, "tool_choice.tools[0].x", true},
	} {
		t.Run(name, func(t *testing.T) {
			got := refused(t, defaultConfig(), `{"model":"m","input":"x",`+twoTools+`,"tool_choice":`+tc.choice+`}`)
			if got.Param != tc.param || got.Unsupported != tc.unsupported {
				t.Errorf("got %+v, want %q unsupported=%v", got, tc.param, tc.unsupported)
			}
		})
	}
}

func TestTranslateGenerationControls(t *testing.T) {
	for name, tc := range map[string]struct{ request, want string }{
		"none set":    {``, ``},
		"zero":        {`"temperature":0,"top_p":0`, `{"temperature":0,"top_p":0}`},
		"one":         {`"temperature":1,"top_p":1`, `{"temperature":1,"top_p":1}`},
		"limit":       {`"max_output_tokens":2147483647`, `{"max_output_tokens":2147483647}`},
		"fraction":    {`"temperature":0.10`, `{"temperature":0.10}`},
		"only top p":  {`"top_p":0.95`, `{"top_p":0.95}`},
		"null values": {`"temperature":null,"top_p":null,"max_output_tokens":null,"reasoning":null`, ``},
	} {
		t.Run(name, func(t *testing.T) {
			request := `{"model":"m","input":"x"`
			if tc.request != "" {
				request += "," + tc.request
			}
			got := translate(t, defaultConfig(), request+"}")
			if config := wireField(t, got, "generation_config"); config != tc.want {
				t.Errorf("generation_config = %q, want %q", config, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct{ request, param string }{
		"temperature text":   {`"temperature":"0.5"`, "temperature"},
		"temperature bool":   {`"temperature":true`, "temperature"},
		"top_p object":       {`"top_p":{}`, "top_p"},
		"huge number":        {`"temperature":1e999`, "temperature"},
		"tokens zero":        {`"max_output_tokens":0`, "max_output_tokens"},
		"tokens negative":    {`"max_output_tokens":-5`, "max_output_tokens"},
		"tokens fraction":    {`"max_output_tokens":10.5`, "max_output_tokens"},
		"tokens whole float": {`"max_output_tokens":10.0`, "max_output_tokens"},
		"tokens exponent":    {`"max_output_tokens":1e3`, "max_output_tokens"},
		"tokens over int32":  {`"max_output_tokens":2147483648`, "max_output_tokens"},
		"tokens text":        {`"max_output_tokens":"100"`, "max_output_tokens"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refused(t, defaultConfig(), `{"model":"m","input":"x",`+tc.request+`}`); got.Param != tc.param {
				t.Errorf("got %+v, want %q", got, tc.param)
			}
		})
	}
}

func TestTranslateReasoning(t *testing.T) {
	for name, tc := range map[string]struct{ reasoning, want string }{
		"minimal":      {`{"effort":"minimal"}`, `{"thinking_level":"minimal"}`},
		"low":          {`{"effort":"low"}`, `{"thinking_level":"low"}`},
		"medium":       {`{"effort":"medium"}`, `{"thinking_level":"medium"}`},
		"high":         {`{"effort":"high"}`, `{"thinking_level":"high"}`},
		"xhigh":        {`{"effort":"xhigh"}`, `{"thinking_level":"xhigh"}`},
		"summary auto": {`{"summary":"auto"}`, `{"thinking_summaries":"auto"}`},
		"summary none": {`{"summary":"none"}`, `{"thinking_summaries":"none"}`},
		"both":         {`{"effort":"low","summary":"auto"}`, `{"thinking_level":"low","thinking_summaries":"auto"}`},
		"nulls":        {`{"effort":null,"summary":null}`, ``},
		"extra null":   {`{"effort":"low","generate_summary":null}`, `{"thinking_level":"low"}`},
	} {
		t.Run(name, func(t *testing.T) {
			got := translate(t, defaultConfig(), `{"model":"m","input":"x","reasoning":`+tc.reasoning+`}`)
			if config := wireField(t, got, "generation_config"); config != tc.want {
				t.Errorf("generation_config = %q, want %q", config, tc.want)
			}
		})
	}
	for name, tc := range map[string]struct {
		reasoning   string
		param       string
		unsupported bool
	}{
		"effort none":     {`{"effort":"none"}`, "reasoning.effort", true},
		"effort max":      {`{"effort":"max"}`, "reasoning.effort", false},
		"effort case":     {`{"effort":"High"}`, "reasoning.effort", false},
		"effort number":   {`{"effort":3}`, "reasoning.effort", false},
		"summary concise": {`{"summary":"concise"}`, "reasoning.summary", true},
		"summary long":    {`{"summary":"detailed"}`, "reasoning.summary", true},
		"summary other":   {`{"summary":"x"}`, "reasoning.summary", false},
		"summary bool":    {`{"summary":true}`, "reasoning.summary", false},
		"legacy summary":  {`{"generate_summary":"auto"}`, "reasoning.generate_summary", true},
		"not object":      {`"high"`, "reasoning", false},
		"array":           {`[]`, "reasoning", false},
	} {
		t.Run(name, func(t *testing.T) {
			got := refused(t, defaultConfig(), `{"model":"m","input":"x","reasoning":`+tc.reasoning+`}`)
			if got.Param != tc.param || got.Unsupported != tc.unsupported {
				t.Errorf("got %+v, want %q unsupported=%v", got, tc.param, tc.unsupported)
			}
		})
	}
}

func TestTranslateTextFormat(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"text":        {`{"format":{"type":"text"}}`, `{"mime_type":"text/plain","type":"text"}`},
		"json object": {`{"format":{"type":"json_object"}}`, `{"mime_type":"application/json","type":"text"}`},
		"schema": {`{"format":{"type":"json_schema","name":"n","description":"d","strict":true,"schema":{ "type": "object", "properties": {"a": {"type":"string"}}}}}`,
			`{"mime_type":"application/json","schema":{"type":"object","properties":{"a":{"type":"string"}}},"type":"text"}`},
		"schema only": {`{"format":{"type":"json_schema","schema":{}}}`, `{"mime_type":"application/json","schema":{},"type":"text"}`},
		"no format":   {`{}`, ``},
		"null format": {`{"format":null,"verbosity":null}`, ``},
	} {
		t.Run(name, func(t *testing.T) {
			got := translate(t, defaultConfig(), `{"model":"m","input":"x","text":`+tc.text+`}`)
			if format := wireField(t, got, "response_format"); format != tc.want {
				t.Errorf("response_format = %q, want %q", format, tc.want)
			}
			for _, deprecated := range []string{"response_mime_type", "response_modalities"} {
				if strings.Contains(string(got.Body), deprecated) {
					t.Errorf("deprecated field %s was sent", deprecated)
				}
			}
		})
	}
	for name, tc := range map[string]struct {
		text        string
		param       string
		unsupported bool
	}{
		"verbosity":             {`{"verbosity":"low"}`, "text.verbosity", true},
		"verbosity with format": {`{"verbosity":"medium","format":{"type":"text"}}`, "text.verbosity", true},
		"not object":            {`"json"`, "text", false},
		"format string":         {`{"format":"json_object"}`, "text.format", false},
		"no type":               {`{"format":{}}`, "text.format.type", false},
		"unknown type":          {`{"format":{"type":"grammar"}}`, "text.format.type", true},
		"text extra":            {`{"format":{"type":"text","schema":{}}}`, "text.format.schema", true},
		"object extra":          {`{"format":{"type":"json_object","schema":{}}}`, "text.format.schema", true},
		"no schema":             {`{"format":{"type":"json_schema","name":"n"}}`, "text.format.schema", false},
		"schema bool":           {`{"format":{"type":"json_schema","schema":true}}`, "text.format.schema", false},
		"schema string":         {`{"format":{"type":"json_schema","schema":"{}"}}`, "text.format.schema", false},
		"name number":           {`{"format":{"type":"json_schema","name":1,"schema":{}}}`, "text.format.name", false},
		"strict string":         {`{"format":{"type":"json_schema","strict":"y","schema":{}}}`, "text.format.strict", false},
		"schema extra":          {`{"format":{"type":"json_schema","schema":{},"mime_type":"x"}}`, "text.format.mime_type", true},
	} {
		t.Run(name, func(t *testing.T) {
			got := refused(t, defaultConfig(), `{"model":"m","input":"x","text":`+tc.text+`}`)
			if got.Param != tc.param || got.Unsupported != tc.unsupported {
				t.Errorf("got %+v, want %q unsupported=%v", got, tc.param, tc.unsupported)
			}
		})
	}
}
