package execenv

import (
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const readmeCatalogHeading = "## Variable catalog"

var readmeVarRow = regexp.MustCompile("^\\|\\s*`(JAD_[A-Z0-9_]+)`\\s*\\|\\s*([a-z_]+)\\s*\\|")

// readmeCatalog returns the variable name to kind of every table row in the README's
// "Variable catalog" section, and the names that occur more than once.
func readmeCatalog(t *testing.T, text string) (rows map[string]string, duplicates []string) {
	t.Helper()
	rows = map[string]string{}
	in := false
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "## ") {
			in = strings.TrimSpace(line) == readmeCatalogHeading
			continue
		}
		if !in {
			continue
		}
		match := readmeVarRow.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		if _, dup := rows[match[1]]; dup {
			duplicates = append(duplicates, match[1])
		}
		rows[match[1]] = match[2]
	}
	return rows, duplicates
}

func registryKinds(providers []Provider) map[string]string {
	kinds := map[string]string{}
	for _, v := range CoreVariables() {
		kinds[v.Name] = string(v.Kind)
	}
	for _, p := range providers {
		for _, v := range p.Spec().Variables {
			kinds[v.Name] = string(v.Kind)
		}
	}
	return kinds
}

// compareCatalog reports every difference between the README rows and the registry, in
// both directions.
func compareCatalog(rows map[string]string, duplicates []string, want map[string]string) []string {
	var problems []string
	for _, name := range duplicates {
		problems = append(problems, "README lists "+name+" more than once")
	}
	for name, kind := range want {
		got, ok := rows[name]
		switch {
		case !ok:
			problems = append(problems, "README is missing "+name)
		case got != kind:
			problems = append(problems, "README kind of "+name+" is "+got+", registry has "+kind)
		}
	}
	for name := range rows {
		if _, ok := want[name]; !ok {
			problems = append(problems, "README lists unregistered "+name)
		}
	}
	slices.Sort(problems)
	return problems
}

func TestREADMECatalogMatchesRegistry(t *testing.T) {
	raw, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatalf("read README.md: %v", err)
	}
	rows, duplicates := readmeCatalog(t, string(raw))
	want := registryKinds(Providers)
	// The registered names plus the core names are exactly ReservedNames.
	if got := slices.Sorted(maps.Keys(want)); !slices.Equal(got, ReservedNames(Providers)) {
		t.Fatalf("registry names %v differ from ReservedNames %v", got, ReservedNames(Providers))
	}
	if problems := compareCatalog(rows, duplicates, want); len(problems) > 0 {
		t.Fatalf("README catalog differs from the registry:\n%s", strings.Join(problems, "\n"))
	}
	for _, name := range []string{"JAD_RESULT", "JAD_FUNCTIONS_DIR", "JAD_RUNNER_DIR"} {
		if _, ok := rows[name]; ok {
			t.Fatalf("README catalog must not list exec-owned %s as a registered variable", name)
		}
	}
}

// TestREADMECatalogCheckFailsBothWays pins that compareCatalog notices a missing name, an
// extra name, a wrong kind, and a duplicate.
func TestREADMECatalogCheckFailsBothWays(t *testing.T) {
	text := "# x\n\n## Variable catalog\n\n" +
		"| `JAD_A` | path | a |\n| `JAD_A` | path | a again |\n| `JAD_EXTRA` | value | e |\n| `JAD_KIND` | value | k |\n" +
		"\n## Other\n\n| `JAD_OUTSIDE` | value | ignored |\n"
	rows, duplicates := readmeCatalog(t, text)
	want := map[string]string{"JAD_A": "path", "JAD_MISSING": "value", "JAD_KIND": "path"}
	got := strings.Join(compareCatalog(rows, duplicates, want), "\n")
	for _, sub := range []string{
		"README lists JAD_A more than once",
		"README is missing JAD_MISSING",
		"README lists unregistered JAD_EXTRA",
		"README kind of JAD_KIND is value, registry has path",
	} {
		if !strings.Contains(got, sub) {
			t.Fatalf("problems %q lack %q", got, sub)
		}
	}
	if strings.Contains(got, "JAD_OUTSIDE") {
		t.Fatalf("rows outside the catalog section must be ignored: %q", got)
	}
}
