package sessionfs

import (
	"fmt"
	"strings"
	"testing"
)

func TestSubagentTagLimitSettings(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		tags, chars  int64
	}{
		{"defaults", ``, 32, 50},
		{"overrides", `,"max_tags":7,"max_tag_chars":19`, 7, 19},
		{"minimum", `,"max_tags":1,"max_tag_chars":1`, 1, 1},
		{"maximum", `,"max_tags":1000,"max_tag_chars":1000`, 1000, 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeNativeSubagentSettings(subagentSettingsFor(`{"agents":{}`+tc.fields+`}`), "/s/setting.json", "/w", "")
			if err != nil {
				t.Fatal(err)
			}
			if got.MaxTags != tc.tags || got.MaxTagChars != tc.chars {
				t.Fatalf("limits = %d, %d; want %d, %d", got.MaxTags, got.MaxTagChars, tc.tags, tc.chars)
			}
		})
	}
	for _, key := range []string{"max_tags", "max_tag_chars"} {
		for _, value := range []string{"0", "1001", "-1", `"2"`, "1.5"} {
			t.Run(key+"/"+value, func(t *testing.T) {
				_, err := normalizeNativeSubagentSettings(subagentSettingsFor(fmt.Sprintf(`{"agents":{},%q:%s}`, key, value)), "/s/setting.json", "/w", "")
				if err == nil || !strings.Contains(err.Error(), "tools.native.subagent."+key) {
					t.Fatalf("error = %v", err)
				}
			})
		}
	}
}

func TestOwnToolsetTunesSubagentTagLimits(t *testing.T) {
	o := newOwnToolsetFixture(t, leanCoder)
	wsPut(t, o.base, `{"schema_version":1,"native":{"async":{},"subagent":{"agents":{}}}}`)
	wsPut(t, o.own, `{"based_on":"global:coding/full","set":{"native":{"subagent":{"max_tags":4,"max_tag_chars":12}}}}`)
	got, err := o.load(t, "dev/coder")
	if err != nil {
		t.Fatal(err)
	}
	if got.NativeSubagent == nil || got.NativeSubagent.MaxTags != 4 || got.NativeSubagent.MaxTagChars != 12 {
		t.Fatalf("subagent = %+v", got.NativeSubagent)
	}
}
