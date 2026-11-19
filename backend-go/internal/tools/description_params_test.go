package tools

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func decodeSchemaForTest(t *testing.T, schema json.RawMessage) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(schema, &decoded); err != nil {
		t.Fatalf("schema is not JSON: %v\n%s", err, schema)
	}
	return decoded
}

func TestApplyDescriptionParamsSubstitutesDescriptionAndNestedProperties(t *testing.T) {
	schema := json.RawMessage(`{
  "type":"object",
  "properties":{
    "names":{"type":"array","items":{"type":"string","description":"At most {{limit}} names."},"description":"Names; up to {{limit}}."},
    "runs":{"type":"array","items":{"type":"object","properties":{"path":{"type":"string","description":"Path {{note}}."}}}}
  },
  "allOf":[{"description":"Branch {{limit}}","properties":{"extra":{"type":"string","description":"Extra {{limit}}"}}}],
  "additionalProperties":false
}`)
	def := Definition{ID: "native.x", Name: "x", Description: "Lists at most {{limit}} entries {{note}}.", InputSchema: schema}
	got, err := ApplyDescriptionParams(def, map[string]string{"limit": "7", "note": "now"})
	if err != nil {
		t.Fatalf("ApplyDescriptionParams: %v", err)
	}
	if got.Description != "Lists at most 7 entries now." {
		t.Fatalf("Description = %q", got.Description)
	}
	if strings.Contains(string(got.InputSchema), "{{") {
		t.Fatalf("schema still has a token: %s", got.InputSchema)
	}
	decoded := decodeSchemaForTest(t, got.InputSchema)
	properties := decoded["properties"].(map[string]any)
	names := properties["names"].(map[string]any)
	if names["description"] != "Names; up to 7." || names["items"].(map[string]any)["description"] != "At most 7 names." {
		t.Fatalf("names = %v", names)
	}
	path := properties["runs"].(map[string]any)["items"].(map[string]any)["properties"].(map[string]any)["path"].(map[string]any)
	if path["description"] != "Path now." {
		t.Fatalf("items.properties.path = %v", path)
	}
	branch := decoded["allOf"].([]any)[0].(map[string]any)
	if branch["description"] != "Branch 7" || branch["properties"].(map[string]any)["extra"].(map[string]any)["description"] != "Extra 7" {
		t.Fatalf("allOf branch = %v", branch)
	}
	if def.Description != "Lists at most {{limit}} entries {{note}}." || !bytes.Contains(def.InputSchema, []byte("{{limit}}")) {
		t.Fatal("the input definition was changed")
	}
}

func TestApplyDescriptionParamsKeepsValidationKeywordsAndIntegers(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"wait_ms":{"type":"integer","minimum":0,"maximum":120000,"description":"Up to {{ms}} ms."},"mode":{"type":"string","enum":["a","b"]}},"required":["wait_ms"],"additionalProperties":false}`)
	got, err := ApplyDescriptionParams(Definition{ID: "native.x", InputSchema: schema}, map[string]string{"ms": "120000"})
	if err != nil {
		t.Fatalf("ApplyDescriptionParams: %v", err)
	}
	want := `{"additionalProperties":false,"properties":{"mode":{"enum":["a","b"],"type":"string"},"wait_ms":{"description":"Up to 120000 ms.","maximum":120000,"minimum":0,"type":"integer"}},"required":["wait_ms"],"type":"object"}`
	if string(got.InputSchema) != want {
		t.Fatalf("schema =\n%s\nwant\n%s", got.InputSchema, want)
	}
}

func TestApplyDescriptionParamsEscapesValuesAsJSONWithoutHTMLEscaping(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"p":{"type":"string","description":"Note: {{note}}"}}}`)
	value := "say \"hi\"\nthen <b>&</b>"
	got, err := ApplyDescriptionParams(Definition{ID: "native.x", InputSchema: schema}, map[string]string{"note": value})
	if err != nil {
		t.Fatalf("ApplyDescriptionParams: %v", err)
	}
	if strings.Contains(string(got.InputSchema), `\u003c`) || strings.Contains(string(got.InputSchema), `\u0026`) {
		t.Fatalf("schema is HTML-escaped: %s", got.InputSchema)
	}
	description := decodeSchemaForTest(t, got.InputSchema)["properties"].(map[string]any)["p"].(map[string]any)["description"]
	if description != "Note: "+value {
		t.Fatalf("description = %q", description)
	}
}

func TestApplyDescriptionParamsCleansSpacesLeftByAnEmptyNote(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"A file {{note}}. Next line {{note}}\n  second {{note}} ;"}}}`)
	def := Definition{ID: "extension.transcript", Description: "Reads (see {{note}} ) a log {{note}} . Done.\n {{note}}tail", InputSchema: schema}
	got, err := ApplyDescriptionParams(def, map[string]string{"note": ""})
	if err != nil {
		t.Fatalf("ApplyDescriptionParams: %v", err)
	}
	if got.Description != "Reads (see) a log. Done.\ntail" {
		t.Fatalf("Description = %q", got.Description)
	}
	description := decodeSchemaForTest(t, got.InputSchema)["properties"].(map[string]any)["path"].(map[string]any)["description"]
	if description != "A file. Next line\nsecond;" {
		t.Fatalf("path description = %q", description)
	}
}

func TestApplyDescriptionParamsLeavesTextWithoutATokenUntouched(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"a":{"type":"string","description":"keep  two spaces ."},"b":{"type":"string","description":"limit {{n}}"}}}`)
	got, err := ApplyDescriptionParams(Definition{ID: "native.x", InputSchema: schema}, map[string]string{"n": "3"})
	if err != nil {
		t.Fatalf("ApplyDescriptionParams: %v", err)
	}
	if description := decodeSchemaForTest(t, got.InputSchema)["properties"].(map[string]any)["a"].(map[string]any)["description"]; description != "keep  two spaces ." {
		t.Fatalf("a description = %q", description)
	}
}

func TestApplyDescriptionParamsRejectsAnUnresolvedToken(t *testing.T) {
	t.Run("description", func(t *testing.T) {
		_, err := ApplyDescriptionParams(Definition{ID: "native.x", Description: "Up to {{bogus}} items."}, map[string]string{"limit": "1"})
		if err == nil || !strings.Contains(err.Error(), "native.x") || !strings.Contains(err.Error(), "{{bogus}}") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("schema property", func(t *testing.T) {
		schema := json.RawMessage(`{"type":"object","properties":{"p":{"type":"string","description":"Up to {{bogus}}."}}}`)
		_, err := ApplyDescriptionParams(Definition{ID: "native.y", InputSchema: schema}, nil)
		if err == nil || !strings.Contains(err.Error(), "native.y") || !strings.Contains(err.Error(), "{{bogus}}") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("token outside a description", func(t *testing.T) {
		schema := json.RawMessage(`{"type":"object","properties":{"p":{"type":"string","enum":["{{limit}}"],"description":"Up to {{limit}}."}}}`)
		_, err := ApplyDescriptionParams(Definition{Name: "named", InputSchema: schema}, map[string]string{"limit": "1"})
		if err == nil || !strings.Contains(err.Error(), "named") || !strings.Contains(err.Error(), "{{limit}}") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a half-open token", func(t *testing.T) {
		_, err := ApplyDescriptionParams(Definition{ID: "native.z", Description: "Broken {{limit"}, map[string]string{"limit": "1"})
		if err == nil || !strings.Contains(err.Error(), "native.z") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("invalid schema", func(t *testing.T) {
		_, err := ApplyDescriptionParams(Definition{ID: "native.w", InputSchema: json.RawMessage(`{"description":"{{a}}"`)}, map[string]string{"a": "1"})
		if err == nil || !strings.Contains(err.Error(), "native.w") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestApplyDescriptionParamsWithoutATokenReturnsTheDefinitionByteForByte(t *testing.T) {
	schema := json.RawMessage("{\n  \"type\" : \"object\",\n  \"properties\":{\"n\":{\"type\":\"integer\",\"minimum\":0,\"description\":\"two  spaces .\"}}\n}")
	def := Definition{ID: "native.x", Name: "x", Description: "Plain  text .", InputSchema: schema, File: "f.json"}
	got, err := ApplyDescriptionParams(def, map[string]string{"limit": "1"})
	if err != nil {
		t.Fatalf("ApplyDescriptionParams: %v", err)
	}
	if got.Description != def.Description || !bytes.Equal(got.InputSchema, schema) || got.File != "f.json" || got.ID != "native.x" {
		t.Fatalf("definition changed: %+v", got)
	}
	if &got.InputSchema[0] != &schema[0] {
		t.Fatal("the schema was copied, not returned as it was")
	}
}

func TestApplyDescriptionParamsKeepsSchemaBytesWhenOnlyTheDescriptionHasAToken(t *testing.T) {
	schema := json.RawMessage("{\n  \"type\" : \"object\",\n  \"properties\":{\"n\":{\"type\":\"integer\",\"minimum\":0}}\n}")
	got, err := ApplyDescriptionParams(Definition{ID: "native.x", Description: "Up to {{limit}}.", InputSchema: schema}, map[string]string{"limit": "4"})
	if err != nil {
		t.Fatalf("ApplyDescriptionParams: %v", err)
	}
	if got.Description != "Up to 4." || !bytes.Equal(got.InputSchema, schema) {
		t.Fatalf("definition = %q / %q", got.Description, got.InputSchema)
	}
}
