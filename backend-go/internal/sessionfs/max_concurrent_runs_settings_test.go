package sessionfs

import (
	"strconv"
	"strings"
	"testing"
)

func TestMaxConcurrentRunsDefaultsTo64AndTakesBounds(t *testing.T) {
	if defaults := Defaults(); defaults.MaxConcurrentRuns != 64 {
		t.Fatalf("default = %d, want 64", defaults.MaxConcurrentRuns)
	}
	if got := loadServerSetting(t, `{}`); got.MaxConcurrentRuns != 64 {
		t.Fatalf("unset key = %d, want 64", got.MaxConcurrentRuns)
	}
	// An explicit 0 turns the cap off.
	for _, want := range []int{0, 1, 64, 1024} {
		got := loadServerSetting(t, `{"max_concurrent_runs":`+strconv.Itoa(want)+`}`)
		if got.MaxConcurrentRuns != want {
			t.Fatalf("max_concurrent_runs %d loaded as %d", want, got.MaxConcurrentRuns)
		}
	}
}

func TestMaxConcurrentRunsRefusesNonIntegersAndReadsNullAsAbsent(t *testing.T) {
	for _, value := range []string{`"4"`, `1.5`} {
		cwd := t.TempDir()
		writeServerSetting(t, cwd, `{"max_concurrent_runs":`+value+`}`)
		_, err := loadServerSection(cwd)
		if err == nil || !strings.Contains(err.Error(), "server.max_concurrent_runs") {
			t.Fatalf("value %s: error = %v, want server.max_concurrent_runs refused", value, err)
		}
	}
	// Like every other key of the server section, null means the key is absent.
	if got := loadServerSetting(t, `{"max_concurrent_runs":null}`); got.MaxConcurrentRuns != 64 {
		t.Fatalf("null = %d, want the default 64", got.MaxConcurrentRuns)
	}
}

func writeServerSetting(t *testing.T, cwd, server string) {
	t.Helper()
	if err := writeServerSection(cwd, `{"server":`+server+`}`); err != nil {
		t.Fatal(err)
	}
}
