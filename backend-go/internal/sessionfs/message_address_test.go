package sessionfs

import (
	"errors"
	"strings"
	"testing"
)

// The caller of every case: workspace app, session release, profile dev/coder.
var addressCaller = MessageCaller{Workspace: "app", Session: "release", Profile: "dev/coder"}

func TestParseMessageRefForms(t *testing.T) {
	for reference, want := range map[string]string{
		"review/security":                     "local:app/release/review/security",
		"nightly/review/security":             "local:app/nightly/review/security",
		"local:reports/daily/review/auditor":  "local:reports/daily/review/auditor",
		"local:app/release/dev/coder":         "local:app/release/dev/coder",
		"local:remote/main/dev/x":             "local:remote/main/dev/x",
		"local:local/local/local/local":       "local:local/local/local/local",
		"local/dev/x":                         "local:app/local/dev/x",
		"remote/dev/x":                        "local:app/remote/dev/x",
		"a.b_c-d/e.f/g-h":                     "local:app/a.b_c-d/e.f/g-h",
		"local:w.s-1/s_2.x/cat.1/n-1":         "local:w.s-1/s_2.x/cat.1/n-1",
		"release/dev/coder":                   "local:app/release/dev/coder",
		"dev/coder":                           "local:app/release/dev/coder",
		"reports/daily/review/auditor":        "local:reports/daily/review/auditor",
		"app/nightly/review/security":         "local:app/nightly/review/security",
		"a.b/c.d/e-f/g_h":                     "local:a.b/c.d/e-f/g_h",
		"local:reports/daily/dev/Reviewer.v2": "local:reports/daily/dev/Reviewer.v2",
	} {
		ref, err := ParseMessageRef(reference, addressCaller)
		if err != nil {
			t.Errorf("%q: %v", reference, err)
			continue
		}
		if ref.Canonical() != want {
			t.Errorf("%q = %s, want %s", reference, ref.Canonical(), want)
		}
	}
}

// Wrong segment counts, stray colons, traversal and empty segments are all the same error: no
// form is ever guessed, searched or defaulted.
func TestParseMessageRefRefusesEverythingElse(t *testing.T) {
	for _, reference := range []string{
		"",
		"local:reports/daily/auditor",
		"local:reports/daily/review/auditor/extra",
		"local:reports",
		"local:",
		"local:/s/c/n",
		"remote:box/main/review/reviewer",
		"remote:box-proj/review/reviewer",
		"reports:daily/review/auditor",
		"local:reports:daily/review/auditor",
		"local:local:reports/daily/review/auditor",
		"a:b/c/d",
		"a/b/c/d/e",
		"coder",
		"reviewer",
		"local:a/b/c",
		"local:a/b/c/d/e",
		"local:ws",
		"local:ws/sess",
		"profile:review/security/extra",
		"../review/reviewer",
		"./review/reviewer",
		"review/..",
		"release/../coder",
		"local:../s/c/n",
		"local:w/./c/n",
		"local:w/s/c/..",
		"a//b",
		"/a/b",
		"a/b/",
		".hidden",
		"dev/.hidden",
		"-lead/x",
		"a b/c",
		"a*/b",
		"a?/b",
		"a[b]/c",
		"a\\b/c",
		"dev/coder\n",
		" dev/coder",
		"LOCAL:w/s/c/n",
		"profile:",
		"profile:reviewer",
		"profile:release/dev/reviewer",
		"profile:app/release/dev/reviewer",
		"profile:local:app/release/dev/reviewer",
		"profile:profile:dev/reviewer",
		"profile:dev:reviewer/x",
		"profile:dev//reviewer",
		"profile:/dev/reviewer",
		"profile:dev/",
		"profile:../reviewer",
		"profile:dev/..",
		"profile:dev/.hidden",
		"profile:dev/reviewer ",
		"PROFILE:dev/reviewer",
		"local:profile:dev/reviewer",
		"local:w/s/c/n ",
		"local:" + strings.Repeat("w", 65) + "/s/c/n",
		"local:w/" + strings.Repeat("s", 129) + "/c/n",
	} {
		if ref, err := ParseMessageRef(reference, addressCaller); !errors.Is(err, ErrInvalidMessageRef) {
			t.Errorf("%q = %v, %v; want ErrInvalidMessageRef", reference, ref, err)
		}
	}
	// A caller without a workspace has nothing to default an unqualified address to.
	if _, err := ParseMessageRef("dev/coder", MessageCaller{Session: "release"}); !errors.Is(err, ErrInvalidMessageRef) {
		t.Errorf("no caller workspace: %v", err)
	}
}

func TestMessageRefOwnAndReference(t *testing.T) {
	for reference, test := range map[string]struct {
		own  bool
		want string
	}{
		"dev/reviewer":                   {true, "release"},
		"app/nightly/dev/reviewer":       {false, "nightly"},
		"reports/daily/dev/x":            {false, "reports:daily"},
		"release/dev/reviewer":           {true, "release"},
		"local:app/release/dev/reviewer": {true, "release"},
		"nightly/dev/reviewer":           {false, "nightly"},
		"local:app/nightly/dev/reviewer": {false, "nightly"},
		"local:reports/release/dev/x":    {false, "reports:release"},
		"local:reports/daily/dev/x":      {false, "reports:daily"},
	} {
		ref, err := ParseMessageRef(reference, addressCaller)
		if err != nil {
			t.Fatal(err)
		}
		if ref.Own(addressCaller) != test.own || ref.Reference(addressCaller) != test.want {
			t.Errorf("%q: own %v reference %q, want %v %q", reference, ref.Own(addressCaller), ref.Reference(addressCaller), test.own, test.want)
		}
	}
}

func TestParseLocalAddress(t *testing.T) {
	for raw, want := range map[string]LocalAddress{
		"review/security":                    {Kind: LocalAddressProfile, Profile: "review/security"},
		"nightly/review/security":            {Kind: LocalAddressProfile, Session: "nightly", Profile: "review/security"},
		"reports/daily/review/auditor":       {Kind: LocalAddressProfile, Workspace: "reports", Session: "daily", Profile: "review/auditor"},
		"local:reports/daily/review/auditor": {Kind: LocalAddressProfile, Workspace: "reports", Session: "daily", Profile: "review/auditor"},
		"local:reports/daily":                {Kind: LocalAddressSession, Workspace: "reports", Session: "daily"},
		"local:reports":                      {Kind: LocalAddressWorkspace, Workspace: "reports"},
		"local:a.b_c-d":                      {Kind: LocalAddressWorkspace, Workspace: "a.b_c-d"},
	} {
		got, err := ParseLocalAddress(raw)
		if err != nil || got != want {
			t.Errorf("%q = %+v, %v; want %+v", raw, got, err, want)
		}
	}
}

func TestParseLocalAddressRefuses(t *testing.T) {
	for _, raw := range []string{
		"", "coder", "local:", "local:a/b/c", "local:a/b/c/d/e", "a/b/c/d/e", "local:/", "local:a/", "local:a//b",
		"profile:review/security", "profile:", "local:profile:a", "local:a:b", "a:b/c/d", "remote:box/main", "remote:box/main/review/reviewer",
		"local:..", "local:a/..", "local:.hidden", "local:-a", "local: a", "local:a ", "LOCAL:a", "a/b/c/d ",
		"local:" + strings.Repeat("w", 65), "local:w/" + strings.Repeat("s", 129), "w/" + strings.Repeat("s", 129) + "/c/n",
	} {
		if got, err := ParseLocalAddress(raw); !errors.Is(err, ErrInvalidMessageRef) {
			t.Errorf("%q = %+v, %v; want ErrInvalidMessageRef", raw, got, err)
		}
	}
}

// A workspace-led address is the same as the local: form of it.
func TestParseLocalAddressWorkspaceLedIsLocal(t *testing.T) {
	plain, err := ParseLocalAddress("reports/daily/review/auditor")
	if err != nil {
		t.Fatal(err)
	}
	local, err := ParseLocalAddress("local:reports/daily/review/auditor")
	if err != nil || plain != local {
		t.Fatalf("%+v vs %+v, %v", plain, local, err)
	}
}

func TestParseMessageRefRefusesSessionAndWorkspaceAddresses(t *testing.T) {
	for _, reference := range []string{"local:reports", "local:reports/daily", "local:a/b/c"} {
		if _, err := ParseMessageRef(reference, addressCaller); !errors.Is(err, ErrInvalidMessageRef) {
			t.Errorf("%q: %v", reference, err)
		}
	}
}

func TestLocalAddressSessionRefAndCanonical(t *testing.T) {
	for _, test := range []struct {
		raw, sessionRef, canonical string
	}{
		{"review/security", "", "review/security"},
		{"nightly/review/security", "nightly", "nightly/review/security"},
		{"reports/daily/review/auditor", "reports:daily", "local:reports/daily/review/auditor"},
		{"local:reports/daily/review/auditor", "reports:daily", "local:reports/daily/review/auditor"},
		{"local:reports/daily", "reports:daily", "local:reports/daily"},
		{"local:reports", "", "local:reports"},
	} {
		address, err := ParseLocalAddress(test.raw)
		if err != nil {
			t.Fatal(err)
		}
		if address.SessionRef() != test.sessionRef || address.Canonical() != test.canonical {
			t.Errorf("%q: session ref %q canonical %q, want %q %q", test.raw, address.SessionRef(), address.Canonical(), test.sessionRef, test.canonical)
		}
	}
}

func TestFormatLocalPaths(t *testing.T) {
	for _, test := range []struct {
		workspace, session, profile, wantProfile, wantSession string
	}{
		{"a", "s1", "dev/coder", "local:a/s1/dev/coder", "local:a/s1"},
		{"a", "a:s1", "dev/coder", "local:a/s1/dev/coder", "local:a/s1"},
		{"", "b:s1", "dev/coder", "local:b/s1/dev/coder", "local:b/s1"},
		{"a", "b:s1", "dev/coder", "local:b/s1/dev/coder", "local:b/s1"},
		{"", "local:ws/s1", "dev/coder", "local:ws/s1/dev/coder", "local:ws/s1"},
		{"a", "local:ws/s1", "dev/coder", "local:ws/s1/dev/coder", "local:ws/s1"},
		{"", "local:s1", "dev/coder", "local:local/s1/dev/coder", "local:local/s1"},
		{"", "s1", "dev/coder", "s1/dev/coder", "s1"},
		{"", "", "dev/coder", "dev/coder", ""},
		{"a", "", "dev/coder", "dev/coder", ""},
	} {
		if got := FormatLocalProfilePath(test.workspace, test.session, test.profile); got != test.wantProfile {
			t.Errorf("profile %+v = %q", test, got)
		}
		if got := FormatLocalSessionPath(test.workspace, test.session); got != test.wantSession {
			t.Errorf("session %+v = %q", test, got)
		}
	}
}

func TestParseSessionAddress(t *testing.T) {
	good := map[string][2]string{
		"":                       {"", ""},
		"main":                   {"", "main"},
		"ws/main":                {"ws", "main"},
		"a.b-c_1/s.1":            {"a.b-c_1", "s.1"},
		strings.Repeat("s", 128): {"", strings.Repeat("s", 128)},
	}
	for raw, want := range good {
		workspace, session, err := ParseSessionAddress(raw)
		if err != nil || workspace != want[0] || session != want[1] {
			t.Errorf("ParseSessionAddress(%q) = %q, %q, %v; want %q, %q", raw, workspace, session, err, want[0], want[1])
		}
	}
	for _, raw := range []string{
		" ", "/", "ws/", "/main", "a/b/c", "a//b", "local:ws/main", "remote:peer/main", "ws:main", "main:", ":", "-x", "ws/-x", "..", ".", "ws/..", "a b", "ws/ma in",
		strings.Repeat("s", 129), strings.Repeat("w", 65) + "/main", "ws/main/dev/coder",
	} {
		if workspace, session, err := ParseSessionAddress(raw); !errors.Is(err, ErrInvalidMessageRef) || workspace != "" || session != "" {
			t.Errorf("ParseSessionAddress(%q) = %q, %q, %v; want ErrInvalidMessageRef", raw, workspace, session, err)
		}
	}
}
