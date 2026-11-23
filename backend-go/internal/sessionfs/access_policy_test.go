package sessionfs

import (
	"path/filepath"
	"strings"
	"testing"
)

const accessProfileBase = `"models":["openai/default"],"model_default":"openai/default"`

// accessFixture is a workspace with the access of each layer; an empty text leaves the layer's
// file as the fixture writes it.
func accessFixture(t *testing.T, global, workspace, session, profile string) (wsFixture, string, Location) {
	t.Helper()
	f := newWSFixture(t)
	if global != "" {
		f.globalJSON(t, `{"access":`+global+`}`)
	}
	workspaceJSON := `{}`
	if workspace != "" {
		workspaceJSON = `{"access":` + workspace + `}`
	}
	w := f.workspace(t, "proj", workspaceJSON)
	if session != "" {
		wsPut(t, filepath.Join(w, ".jad", "sessions", "s1.json"), `{"schema_version":1,"access":`+session+`}`)
	}
	if profile != "" {
		wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "coder.json"), `{`+accessProfileBase+`,"access":`+profile+`}`)
	}
	return f, w, f.reload(t, w)
}

func TestAccessNearestLevelWins(t *testing.T) {
	for name, c := range map[string]struct {
		global, workspace, session, profile string
		wantLevel, wantSource               string
	}{
		"nothing is set":             {"", "", "", "", AccessLocal, "default"},
		"global":                     {`"none"`, "", "", "", AccessNone, "global"},
		"workspace over global":      {`"none"`, `"workspace"`, "", "", AccessWorkspace, "workspace"},
		"session over workspace":     {`"none"`, `"workspace"`, `"open"`, "", AccessOpen, "session"},
		"profile over session":       {`"none"`, `"workspace"`, `"open"`, `"session"`, AccessSession, "profile"},
		"profile only":               {"", "", "", `"open"`, AccessOpen, "profile"},
		"session tightens workspace": {"", `"open"`, `"none"`, "", AccessNone, "session"},
		"profile opens a closed one": {"", `"workspace"`, "", `"open"`, AccessOpen, "profile"},
		"global open":                {`"open"`, "", "", "", AccessOpen, "global"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, location := accessFixture(t, c.global, c.workspace, c.session, c.profile)
			info, err := ReadLayoutProfileInfo(location)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.ProfileAccess["dev/coder"]; got.Level != c.wantLevel || got.Source != c.wantSource {
				t.Errorf("profile access = %+v, want %s from %s", got, c.wantLevel, c.wantSource)
			}
			target, err := ReadLayoutTargetAccess(location, "dev/coder")
			if err != nil || target != info.ProfileAccess["dev/coder"] {
				t.Errorf("target access = %+v, %v; ReadLayoutProfileInfo says %+v", target, err, info.ProfileAccess["dev/coder"])
			}
			// The session's own level has no profile layer.
			session, err := ReadLayoutTargetAccess(location, "")
			if err != nil || session != info.SessionAccess {
				t.Errorf("session access = %+v, %v; ReadLayoutProfileInfo says %+v", session, err, info.SessionAccess)
			}
			if c.profile != "" && c.session == "" && c.workspace == "" && c.global == "" && info.SessionAccess.Source != "default" {
				t.Errorf("the session level ignores the profile: %+v", info.SessionAccess)
			}
		})
	}
}

func TestAccessValuesAreStrictAtEveryLayer(t *testing.T) {
	for _, level := range []string{AccessNone, AccessSession, AccessWorkspace, AccessLocal, AccessOpen} {
		for layer := 0; layer < 4; layer++ {
			values := make([]string, 4)
			values[layer] = `"` + level + `"`
			_, _, location := accessFixture(t, values[0], values[1], values[2], values[3])
			if _, err := ReadLayoutProfileInfo(location); err != nil {
				t.Errorf("%s at layer %d: %v", level, layer, err)
			}
		}
	}
	for _, bad := range []string{`null`, `""`, `"Open"`, `"remote"`, `" open"`, `true`, `1`, `["open"]`, `{}`} {
		t.Run("global "+bad, func(t *testing.T) {
			f := newWSFixture(t)
			f.globalJSON(t, `{"access":`+bad+`}`)
			w := f.workspace(t, "proj", `{}`)
			if _, err := f.load(w); err == nil || !strings.Contains(err.Error(), "access must be one of none, session, workspace, local, open") {
				t.Errorf("global.json: %v", err)
			}
		})
		t.Run("workspace "+bad, func(t *testing.T) {
			f := newWSFixture(t)
			w := f.workspace(t, "proj", `{"access":`+bad+`}`)
			if _, err := f.load(w); err == nil || !strings.Contains(err.Error(), "workspace.json: access must be one of") {
				t.Errorf("workspace.json: %v", err)
			}
		})
		t.Run("session "+bad, func(t *testing.T) {
			f := newWSFixture(t)
			w := f.workspace(t, "proj", `{}`)
			wsPut(t, filepath.Join(w, ".jad", "sessions", "s1.json"), `{"schema_version":1,"access":`+bad+`}`)
			config := wsMustLoad(t, f, w)
			if _, err := wsSession(t, config, "s1", ""); err == nil || !strings.Contains(err.Error(), "s1.json: access must be one of") {
				t.Errorf("session load: %v", err)
			}
			location, err := Resolve(config.Roots, "s1")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ReadLayoutProfileInfo(location); err == nil || !strings.Contains(err.Error(), "access must be one of") {
				t.Errorf("ReadLayoutProfileInfo: %v", err)
			}
			if _, err := ReadLayoutTargetAccess(location, ""); err == nil {
				t.Error("ReadLayoutTargetAccess accepted it")
			}
			// jad check and the model route read the session through readLayoutSession.
			if _, err := readLayoutSession(location); err == nil || !strings.Contains(err.Error(), "access must be one of") {
				t.Errorf("readLayoutSession: %v", err)
			}
		})
		t.Run("profile "+bad, func(t *testing.T) {
			f := newWSFixture(t)
			w := f.workspace(t, "proj", `{}`)
			wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "coder.json"), `{`+accessProfileBase+`,"access":`+bad+`}`)
			config := wsMustLoad(t, f, w)
			if _, err := wsSession(t, config, "s1", "dev/coder"); err == nil || !strings.Contains(err.Error(), "coder.json: access must be one of") {
				t.Errorf("profile load: %v", err)
			}
			location, err := Resolve(config.Roots, "s1")
			if err != nil {
				t.Fatal(err)
			}
			if info, err := ReadLayoutProfileInfo(location); err != nil || len(info.Profiles) != 0 {
				t.Errorf("a profile with a bad access is left out: %+v, %v", info, err)
			}
			if _, err := ReadLayoutTargetAccess(location, "dev/coder"); err == nil || !strings.Contains(err.Error(), "access must be one of") {
				t.Errorf("ReadLayoutTargetAccess: %v", err)
			}
		})
	}
}

func TestBoundaryAndLevelMatrix(t *testing.T) {
	for name, c := range map[string]struct{ got, want AccessBoundary }{
		"same profile":                    {BoundaryBetween("w", "s", "p", "w", "s", "p"), AccessBoundarySelf},
		"another profile":                 {BoundaryBetween("w", "s", "p", "w", "s", "q"), AccessBoundarySession},
		"another session, same profile":   {BoundaryBetween("w", "s", "p", "w", "t", "p"), AccessBoundaryWorkspace},
		"another session":                 {BoundaryBetween("w", "s", "p", "w", "t", "q"), AccessBoundaryWorkspace},
		"another workspace, same names":   {BoundaryBetween("w", "s", "p", "x", "s", "p"), AccessBoundaryLocal},
		"a remote caller":                 {BoundaryBetween("", "", "", "w", "s", "p"), AccessBoundaryRemote},
		"a remote caller with names":      {BoundaryBetween("", "s", "p", "", "s", "p"), AccessBoundaryRemote},
		"another workspace, other names":  {BoundaryBetween("w", "s", "p", "x", "t", "q"), AccessBoundaryLocal},
		"empty target workspace is local": {BoundaryBetween("w", "s", "p", "", "s", "p"), AccessBoundaryLocal},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", name, c.got, c.want)
		}
	}
	allowed := map[string][]AccessBoundary{
		AccessNone:      {AccessBoundarySelf},
		AccessSession:   {AccessBoundarySelf, AccessBoundarySession},
		AccessWorkspace: {AccessBoundarySelf, AccessBoundarySession, AccessBoundaryWorkspace},
		AccessLocal:     {AccessBoundarySelf, AccessBoundarySession, AccessBoundaryWorkspace, AccessBoundaryLocal},
		AccessOpen:      {AccessBoundarySelf, AccessBoundarySession, AccessBoundaryWorkspace, AccessBoundaryLocal, AccessBoundaryRemote},
		"":              {AccessBoundarySelf},
		"bogus":         {AccessBoundarySelf},
	}
	for level, want := range allowed {
		for boundary := AccessBoundarySelf; boundary <= AccessBoundaryRemote; boundary++ {
			expected := false
			for _, ok := range want {
				expected = expected || ok == boundary
			}
			if got := AccessAllows(level, boundary); got != expected {
				t.Errorf("AccessAllows(%q, %d) = %v, want %v", level, boundary, got, expected)
			}
			if got := (ResolvedAccess{Level: level}).Allows(boundary); got != expected {
				t.Errorf("ResolvedAccess{%q}.Allows(%d) = %v, want %v", level, boundary, got, expected)
			}
		}
	}
	if DefaultAccess != AccessLocal {
		t.Errorf("DefaultAccess = %q", DefaultAccess)
	}
}

func TestReadLayoutTargetAccessRefusesBadTargets(t *testing.T) {
	_, w, location := accessFixture(t, "", "", "", "")
	wsPut(t, filepath.Join(filepath.Dir(w), "outside.json"), `{"access":"open"}`)
	wsPut(t, filepath.Join(w, ".jad", "profiles", "dev", "broken.json"), `{not json`)
	for _, id := range []string{"coder", "dev/", "/coder", "dev/coder/x", "../outside", "dev/../../../outside", "dev/..", "dev/.coder", "dev/co der", "dev/*", "dev/missing", "nodir/coder", "dev/broken"} {
		if got, err := ReadLayoutTargetAccess(location, id); err == nil {
			t.Errorf("%q: %+v", id, got)
		}
	}
	if got, err := ReadLayoutTargetAccess(location, "dev/coder"); err != nil || got.Level != AccessLocal || got.Source != "default" {
		t.Errorf("dev/coder: %+v, %v", got, err)
	}
}

func TestSelfEditCannotChangeAccess(t *testing.T) {
	const refused = "access may not be changed by the profile itself"
	for _, level := range []string{ProfileSelfEditOn, ProfileSelfEditFull} {
		for name, c := range map[string]struct{ file, edit string }{
			"adds it":    {`{` + accessProfileBase + `}`, `{` + accessProfileBase + `,"access":"open"}`},
			"changes it": {`{` + accessProfileBase + `,"access":"none"}`, `{` + accessProfileBase + `,"access":"open"}`},
			"removes it": {`{` + accessProfileBase + `,"access":"none"}`, `{` + accessProfileBase + `}`},
			"empties it": {`{` + accessProfileBase + `,"access":"none"}`, `{` + accessProfileBase + `,"access":""}`},
		} {
			e := newEditFixture(t, `{"profile_self_edit":"full"}`, `{"profile_self_edit":"`+level+`"}`, c.file)
			if _, err := e.edit(t, c.edit); err == nil || !strings.Contains(err.Error(), refused) {
				t.Errorf("%s %s: %v", level, name, err)
			}
		}
		// An edit that leaves access as it is goes through, and the level stays.
		e := newEditFixture(t, `{"profile_self_edit":"full"}`, `{"profile_self_edit":"`+level+`"}`, `{`+accessProfileBase+`,"access":"none"}`)
		if _, err := e.edit(t, `{`+accessProfileBase+`,"access":"none","instructions":"be brief"}`); err != nil {
			t.Errorf("%s: an edit that leaves access as it is: %v", level, err)
		}
		if got, err := ReadLayoutTargetAccess(e.location, "dev/coder"); err != nil || got.Level != AccessNone {
			t.Errorf("%s: access after the edit: %+v, %v", level, got, err)
		}
	}
}
