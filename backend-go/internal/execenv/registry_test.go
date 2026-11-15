package execenv

import (
	"slices"
	"strings"
	"testing"
)

type stubProvider struct {
	spec  ProviderSpec
	build func(src Source, out *Builder) error
}

func (p stubProvider) Spec() ProviderSpec { return p.spec }
func (p stubProvider) Build(src Source, out *Builder) error {
	if p.build == nil {
		return nil
	}
	return p.build(src, out)
}

func TestProvidersRegistryValid(t *testing.T) {
	if err := ValidateRegistry(Providers); err != nil {
		t.Fatalf("ValidateRegistry(Providers) failed: %v", err)
	}
}

func TestValidateRegistryAcceptsValidProviders(t *testing.T) {
	providers := []Provider{
		stubProvider{
			spec: ProviderSpec{
				Section: "alpha",
				Variables: []VarSpec{
					{Name: "JAD_ALPHA_FILE", Kind: VarPath, Description: "Alpha file path."},
					{Name: "JAD_ALPHA_LIST", Kind: VarPathList, Description: "Alpha path list."},
				},
			},
		},
		stubProvider{
			spec: ProviderSpec{
				Section: "beta",
				Variables: []VarSpec{
					{Name: "JAD_BETA_VAL", Kind: VarValue, Description: "Beta value."},
					{Name: "JAD_BETA_SNAP", Kind: VarSnapshot, Description: "Beta snapshot."},
				},
			},
		},
	}
	if err := ValidateRegistry(providers); err != nil {
		t.Fatalf("expected valid registry, got %v", err)
	}
}

func TestValidateRegistryRejectsViolations(t *testing.T) {
	validVar := func(name string) VarSpec {
		return VarSpec{Name: name, Kind: VarValue, Description: "Valid description."}
	}

	cases := []struct {
		name      string
		providers []Provider
		wantSub   string
	}{
		{
			name:      "nil provider",
			providers: []Provider{nil},
			wantSub:   "nil",
		},
		{
			name: "empty section",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "", Variables: []VarSpec{validVar("JAD_ONE")}}},
			},
			wantSub: "invalid section",
		},
		{
			name: "whitespace in section",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "bad section", Variables: []VarSpec{validVar("JAD_ONE")}}},
			},
			wantSub: "invalid section",
		},
		{
			name: "reserved section version",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "version", Variables: []VarSpec{validVar("JAD_ONE")}}},
			},
			wantSub: "core manifest key",
		},
		{
			name: "reserved section errors",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "errors", Variables: []VarSpec{validVar("JAD_ONE")}}},
			},
			wantSub: "core manifest key",
		},
		{
			name: "reserved section variables",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "variables", Variables: []VarSpec{validVar("JAD_ONE")}}},
			},
			wantSub: "core manifest key",
		},
		{
			name: "reserved section kind",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "kind", Variables: []VarSpec{validVar("JAD_ONE")}}},
			},
			wantSub: "core manifest key",
		},
		{
			name: "reserved section plan_mode",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "plan_mode", Variables: []VarSpec{validVar("JAD_ONE")}}},
			},
			wantSub: "core manifest key",
		},
		{
			name: "duplicate section",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "dup", Variables: []VarSpec{validVar("JAD_ONE")}}},
				stubProvider{spec: ProviderSpec{Section: "dup", Variables: []VarSpec{validVar("JAD_TWO")}}},
			},
			wantSub: "duplicate provider section",
		},
		{
			name: "missing JAD_ prefix",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{validVar("FOO_BAR")}}},
			},
			wantSub: "^JAD_[A-Z0-9_]+$",
		},
		{
			name: "lowercase in variable name",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{validVar("JAD_foo")}}},
			},
			wantSub: "^JAD_[A-Z0-9_]+$",
		},
		{
			name: "empty suffix after JAD_",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{validVar("JAD_")}}},
			},
			wantSub: "^JAD_[A-Z0-9_]+$",
		},
		{
			name: "collides with JAD_RESULT",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{validVar("JAD_RESULT")}}},
			},
			wantSub: "exec variable",
		},
		{
			name: "collides with JAD_FUNCTIONS_DIR",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{validVar("JAD_FUNCTIONS_DIR")}}},
			},
			wantSub: "exec variable",
		},
		{
			name: "collides with JAD_RUNNER_DIR",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{validVar("JAD_RUNNER_DIR")}}},
			},
			wantSub: "exec variable",
		},
		{
			name: "collides with JAD_ENV_VERSION",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{validVar("JAD_ENV_VERSION")}}},
			},
			wantSub: "core variable",
		},
		{
			name: "collides with JAD_CONTEXT_FILE",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{validVar("JAD_CONTEXT_FILE")}}},
			},
			wantSub: "core variable",
		},
		{
			name: "duplicate variable across providers",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s1", Variables: []VarSpec{validVar("JAD_SHARED")}}},
				stubProvider{spec: ProviderSpec{Section: "s2", Variables: []VarSpec{validVar("JAD_SHARED")}}},
			},
			wantSub: "declared by both",
		},
		{
			name: "invalid kind",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{{Name: "JAD_ONE", Kind: "bogus", Description: "desc"}}}},
			},
			wantSub: "invalid kind",
		},
		{
			name: "empty description",
			providers: []Provider{
				stubProvider{spec: ProviderSpec{Section: "s", Variables: []VarSpec{{Name: "JAD_ONE", Kind: VarValue, Description: "   "}}}},
			},
			wantSub: "empty description",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateRegistry(tc.providers)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestReservedNamesIncludesAllSpecAndCoreNames(t *testing.T) {
	providers := []Provider{
		stubProvider{
			spec: ProviderSpec{
				Section: "a",
				Variables: []VarSpec{
					{Name: "JAD_Z_VAR", Kind: VarValue, Description: "z"},
					{Name: "JAD_A_VAR", Kind: VarPath, Description: "a"},
				},
			},
		},
	}

	got := ReservedNames(providers)
	want := []string{"JAD_A_VAR", "JAD_CONTEXT_FILE", "JAD_ENV_VERSION", "JAD_Z_VAR"}
	if !slices.Equal(got, want) {
		t.Fatalf("ReservedNames() = %v, want %v", got, want)
	}
	for _, forbidden := range []string{"JAD_RESULT", "JAD_FUNCTIONS_DIR", "JAD_RUNNER_DIR"} {
		if slices.Contains(got, forbidden) {
			t.Fatalf("ReservedNames() should not include exec-owned %s", forbidden)
		}
	}
}
