package sessionfs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/promptcache"
)

var sampleDir = filepath.Join("..", "..", "..", "sample")

// readSchemaExamples returns the examples of a schema file, each as JSON text.
func readSchemaExamples(t *testing.T, name string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(sampleDir, "schemes", name))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Examples []json.RawMessage `json:"examples"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	var examples []string
	for _, example := range schema.Examples {
		examples = append(examples, string(example))
	}
	return examples
}

// The examples of cache-profile.schema.json and the sample profiles follow the schema and load
// with the Go parser, so the documented shapes are the ones jad accepts.
func TestCacheProfileSchemaExamplesAndSamplesLoad(t *testing.T) {
	schema := compileSchema(t, "models/cache-profile.schema.json")
	examples := readSchemaExamples(t, "models/cache-profile.schema.json")
	if len(examples) != 4 {
		t.Fatalf("%d examples, want the four profiles of the design", len(examples))
	}
	for index, example := range examples {
		if !schemaAccepts(t, schema, example) {
			t.Errorf("example %d does not follow the schema: %s", index, example)
		}
		if _, err := promptcache.ParseProfile("example.json", []byte(example)); err != nil {
			t.Errorf("example %d does not load: %v", index, err)
		}
	}
	files, err := filepath.Glob(filepath.Join(sampleDir, "jad", "cache", "*.json"))
	if err != nil || len(files) < 2 {
		t.Fatalf("sample cache profiles = %v, %v", files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !schemaAccepts(t, schema, string(data)) {
			t.Errorf("%s does not follow cache-profile.schema.json", file)
		}
		if _, err := promptcache.ParseProfile(file, data); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}

// cache-profile.schema.json and the Go parser take and refuse the same profiles. The provider's
// own TTL vocabulary (openai 30m|12h, anthropic 5m|1h) and the order/equality of the slots' TTLs are
// the parser's only extra rules.
func TestCacheProfileSchemaAgreesWithTheParser(t *testing.T) {
	schema := compileSchema(t, "models/cache-profile.schema.json")
	for name, test := range map[string]struct {
		profile string
		valid   bool
	}{
		"disabled":                   {`{"mode":"disabled"}`, true},
		"disabled with schema":       {`{"schema_version":1,"description":"off","mode":"disabled"}`, true},
		"standard":                   {`{"mode":"standard"}`, true},
		"standard provider ttl":      {`{"mode":"standard","provider":"anthropic","ttl":"1h"}`, true},
		"advanced minimal":           {`{"mode":"advanced","provider":"openai"}`, true},
		"advanced slots":             {`{"mode":"advanced","provider":"openai","ttl":"12h","breakpoints":{"system":{"enabled":false},"last_turn":{"every":100,"ttl":"30m"},"last_step":{"every":1,"ttl":"30m"}}}`, true},
		"advanced empty breakpoints": {`{"mode":"advanced","provider":"anthropic","breakpoints":{}}`, true},
		"advanced bp3 disabled":      {`{"mode":"advanced","provider":"openai","ttl":"30m","breakpoints":{"last_turn":{"enabled":false},"last_step":{"every":2}}}`, true},
		"advanced bp4 disabled":      {`{"mode":"advanced","provider":"anthropic","ttl":"5m","breakpoints":{"system":{"ttl":"1h"},"last_step":{"enabled":false}}}`, true},

		"no mode":                   {`{"provider":"openai"}`, false},
		"unknown mode":              {`{"mode":"auto"}`, false},
		"disabled with ttl":         {`{"mode":"disabled","ttl":"30m"}`, false},
		"disabled with provider":    {`{"mode":"disabled","provider":"openai"}`, false},
		"disabled with breakpoints": {`{"mode":"disabled","breakpoints":{}}`, false},
		"standard with breakpoints": {`{"mode":"standard","breakpoints":{"system":{}}}`, false},
		"advanced without provider": {`{"mode":"advanced"}`, false},
		"unknown provider":          {`{"mode":"standard","provider":"gemini"}`, false},
		"unknown key":               {`{"mode":"standard","automatic":true}`, false},
		"unknown ttl":               {`{"mode":"standard","ttl":"2h"}`, false},
		"unknown slot":              {`{"mode":"advanced","provider":"openai","breakpoints":{"tools":{}}}`, false},
		"unknown slot key":          {`{"mode":"advanced","provider":"openai","breakpoints":{"system":{"extra":1}}}`, false},
		"every on system":           {`{"mode":"advanced","provider":"openai","breakpoints":{"system":{"every":2}}}`, false},
		"every on compaction_cache": {`{"mode":"advanced","provider":"openai","breakpoints":{"compaction_cache":{"every":2}}}`, false},
		"every zero":                {`{"mode":"advanced","provider":"openai","breakpoints":{"last_turn":{"every":0}}}`, false},
		"every above 100":           {`{"mode":"advanced","provider":"openai","breakpoints":{"last_step":{"every":101}}}`, false},
		"every not an integer":      {`{"mode":"advanced","provider":"openai","breakpoints":{"last_step":{"every":1.5}}}`, false},
		"enabled not a boolean":     {`{"mode":"advanced","provider":"openai","breakpoints":{"system":{"enabled":"yes"}}}`, false},
		"slot ttl unknown":          {`{"mode":"advanced","provider":"openai","breakpoints":{"system":{"ttl":"2h"}}}`, false},
		"schema_version 2":          {`{"schema_version":2,"mode":"standard"}`, false},
		"description not a string":  {`{"description":1,"mode":"standard"}`, false},
		"breakpoints not an object": {`{"mode":"advanced","provider":"openai","breakpoints":[]}`, false},
		"not an object":             {`["standard"]`, false},
	} {
		if got := schemaAccepts(t, schema, test.profile); got != test.valid {
			t.Errorf("%s: the schema accepts = %v, want %v: %s", name, got, test.valid, test.profile)
		}
		_, err := promptcache.ParseProfile("p.json", []byte(test.profile))
		if (err == nil) != test.valid {
			t.Errorf("%s: the parser error = %v, want valid = %v: %s", name, err, test.valid, test.profile)
		}
	}
}

// global.json names the cache folder under catalogs, and a model file names its profile with
// cache_profile; the schemas follow the loader's rules for both.
func TestCacheProfileKeysInTheGlobalAndModelSchemas(t *testing.T) {
	global := compileSchema(t, "settings/global.schema.json")
	if !schemaAccepts(t, global, `{"schema_version":2,"catalogs":{"cache":"profiles-cache"}}`) {
		t.Error("global.json catalogs.cache is refused")
	}
	for _, refused := range []string{`{"catalogs":{"cache":""}}`, `{"catalogs":{"cache":" "}}`, `{"catalogs":{"cache":1}}`, `{"catalogs":{"caches":"x"}}`} {
		if schemaAccepts(t, global, refused) {
			t.Errorf("global.json %s is accepted", refused)
		}
	}
	model := compileSchema(t, "models/model.schema.json")
	for _, name := range []string{"standard", "disabled", "anthropic-5m", "a.b_c-1"} {
		if !schemaAccepts(t, model, `{"model":"m","cache_profile":"`+name+`"}`) {
			t.Errorf("model.json cache_profile %q is refused", name)
		}
	}
	for _, refused := range []string{`""`, `" fast"`, `"-fast"`, `"a/b"`, `"a b"`, `1`, `null`} {
		if schemaAccepts(t, model, `{"model":"m","cache_profile":`+refused+`}`) {
			t.Errorf("model.json cache_profile %s is accepted", refused)
		}
	}
	// The removed anthropic.cache is refused by the adapter schema as well as by the loader.
	if schemaAccepts(t, model, `{"model":"m","api":"anthropic_messages","anthropic":{"cache":{"system":true}}}`) {
		t.Error("model.json takes the removed anthropic.cache")
	}
}

// The sample models follow model.schema.json, and the Anthropic sample names a sample cache
// profile that exists, so a copy of sample/jad loads with the profile it shows.
func TestSampleModelsFollowTheSchemaAndNameTheirCacheProfile(t *testing.T) {
	model := compileSchema(t, "models/model.schema.json")
	files, err := filepath.Glob(filepath.Join(sampleDir, "jad", "models", "*", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("sample models = %v, %v", files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !schemaAccepts(t, model, string(data)) {
			t.Errorf("%s does not follow model.schema.json", file)
		}
	}
	haiku, err := loadModel(filepath.Join(sampleDir, "jad", "models", "cheap", "haiku.json"), "", "", cacheEnv{Dir: filepath.Join(sampleDir, "jad", "cache")})
	if err != nil {
		t.Fatal(err)
	}
	if haiku.CacheProfileName != "anthropic-5m" || haiku.CacheProfile.Mode != promptcache.ModeAdvanced || haiku.CacheProfile.Provider != "anthropic" {
		t.Errorf("haiku cache profile = %q %+v", haiku.CacheProfileName, haiku.CacheProfile)
	}
	// An OpenAI sample names no profile: it runs on the built-in disabled.
	deep, err := loadModel(filepath.Join(sampleDir, "jad", "models", "openai", "gpt-deep.json"), "", "", cacheEnv{Dir: filepath.Join(sampleDir, "jad", "cache")})
	if err != nil || deep.CacheProfileName != promptcache.BuiltinDisabled || deep.CacheProfile.Mode != promptcache.ModeDisabled {
		t.Errorf("gpt-deep cache profile = %q %+v, %v", deep.CacheProfileName, deep.CacheProfile, err)
	}
}
