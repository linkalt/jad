package native

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"jad/backend-go/internal/tools"
)

// requireProfileInfoCut judges got, a render with response_max_bytes = max, against full, the
// same render with room to spare: whole when max holds it, otherwise a prefix of full cut at a
// character boundary within max, ending with the marker when max holds it, with the meta, error
// code and message of full and cut: true, the whole size and max_bytes in the head.
func requireProfileInfoCut(t *testing.T, label string, full, got tools.Result, max int64) {
	t.Helper()
	size := int64(len(full.Body))
	if max >= size {
		if got.Body != full.Body || tools.HasHeadKey(got.Head, "cut") {
			t.Fatalf("%s max=%d: whole body expected: %+v", label, max, got)
		}
		return
	}
	if int64(len(got.Body)) > max || !utf8.ValidString(got.Body) {
		t.Fatalf("%s max=%d: body of %d bytes (valid %v) %q", label, max, len(got.Body), utf8.ValidString(got.Body), got.Body)
	}
	kept := got.Body
	if max >= int64(len(profileInfoCutMarker)) {
		if !strings.HasSuffix(kept, profileInfoCutMarker) {
			t.Fatalf("%s max=%d: no marker: %q", label, max, kept)
		}
		kept = strings.TrimSuffix(kept, profileInfoCutMarker)
		// The cut keeps as much as fits: at most one character less than the room.
		if room := max - int64(len(profileInfoCutMarker)); room-int64(len(kept)) >= utf8.UTFMax {
			t.Fatalf("%s max=%d: kept %d of room %d", label, max, len(kept), room)
		}
	} else if strings.Contains(kept, "[cut") {
		t.Fatalf("%s max=%d: a marker that does not fit was written: %q", label, max, kept)
	}
	if !strings.HasPrefix(full.Body, kept) {
		t.Fatalf("%s max=%d: not a prefix of the body: %q", label, max, kept)
	}
	if !reflect.DeepEqual(got.Meta, full.Meta) || got.Error != full.Error || got.Msg != full.Msg {
		t.Fatalf("%s max=%d: meta, error or message changed:\n%+v\n%+v", label, max, got, full)
	}
	var cut, bytes, maxBytes any
	for _, entry := range got.Head {
		switch entry.Key {
		case "cut":
			cut = entry.Value
		case "bytes":
			bytes = entry.Value
		case "max_bytes":
			maxBytes = entry.Value
		}
	}
	if cut != true || bytes != int(size) || maxBytes != max {
		t.Fatalf("%s max=%d: head = %+v", label, max, got.Head)
	}
}

// Every response_max_bytes from nothing up to the whole body cuts at a character boundary and never
// exceeds the budget, for the three renders of a profile and the three of a sub-agent run, with
// multi-byte, escaped and quoted text.
func TestProfileInfoBodiesAreCutWithinAnyBudget(t *testing.T) {
	subagent := subagentRenderInspection()
	subagent.Detail.CWD = "/é日本\u00e9\"\n"
	subagent.Profile = "日本/x"
	cases := map[string]func(max int64) tools.Result{
		"full": func(max int64) tools.Result {
			in := fullInspection()
			in.Detail.StateDir = "/é\"日本\n"
			return renderProfileInspection(in, max)
		},
		"restricted": func(max int64) tools.Result {
			return renderProfileInspection(ProfileInspection{Workspace: "ü", Session: "s\"", Profile: "日本/x", ContextTokens: renderPtr(9)}, max)
		},
		"remote": func(max int64) tools.Result {
			return renderRemoteProfileDetailUnavailable("remote:p/s/a/b", "日本\u00e9\n\"😀", max)
		},
		"subagent full": func(max int64) tools.Result { return renderSubagentInspection(subagent, max) },
		"subagent restricted": func(max int64) tools.Result {
			in := subagent
			in.Detail = nil
			return renderSubagentInspection(in, max)
		},
		"remote subagent": func(max int64) tools.Result {
			return renderRemoteSubagentSummary("remote:p/s/a/b", "sub_0123abcd", "日本\u00e9\n\"😀", max)
		},
	}
	for name, render := range cases {
		full := render(1 << 20)
		if tools.HasHeadKey(full.Head, "cut") || full.Body == "" {
			t.Fatalf("%s uncut render: %+v", name, full)
		}
		for max := int64(0); max <= int64(len(full.Body))+2; max++ {
			requireProfileInfoCut(t, name, full, render(max), max)
		}
	}
	// A negative budget is none.
	full := renderProfileInspection(fullInspection(), 1<<20)
	if got := renderProfileInspection(fullInspection(), -5); got.Body != "" || !tools.HasHeadKey(got.Head, "cut") || !reflect.DeepEqual(got.Meta, full.Meta) {
		t.Fatalf("negative budget: %+v", got)
	}
}

// A cut result keeps what the uncut one carries: the own profile's body stays an ok result and a
// restricted one stays the profile_detail_unavailable refusal with its reason, both as text with
// the marker and a head that names the cut.
func TestProfileInfoCutKeepsTheResultKind(t *testing.T) {
	own := renderProfileInspection(fullInspection(), 300)
	if !own.Meta.OK || own.Error != "" || !strings.HasSuffix(own.Body, profileInfoCutMarker) || !tools.HasHeadKey(own.Head, "cut") {
		t.Fatalf("own cut: %+v", own)
	}
	restricted := renderProfileInspection(ProfileInspection{Workspace: "w", Session: "s", Profile: "dev/x", ContextTokens: renderPtr(9)}, 40)
	if restricted.Meta.OK || restricted.Error != profileDetailUnavailableCode || restricted.Msg == "" || !strings.HasSuffix(restricted.Body, profileInfoCutMarker) || !tools.HasHeadKey(restricted.Head, "cut") {
		t.Fatalf("restricted cut: %+v", restricted)
	}
	text, err := tools.Render(own)
	if err != nil || !strings.Contains(text, `"cut":true`) || !strings.Contains(text, profileInfoCutMarker) {
		t.Fatalf("rendered: %q (%v)", text, err)
	}
}

// The status times show after the status line when the inspection holds them and are left out
// when it does not, in the own and in the restricted result.
func TestRenderProfileInfoStatusTimes(t *testing.T) {
	const started, finished = "2026-02-19T10:00:00.250Z", "2026-02-19T10:00:07.000Z"
	for name, in := range map[string]ProfileInspection{
		"own":        fullInspection(),
		"restricted": {Workspace: "w", Session: "s", Profile: "dev/x", Status: ProfileStatusDone, ContextTokens: renderPtr(9)},
	} {
		in.Status = ProfileStatusDone
		plain := renderProfileInspection(in, 1<<20).Body
		if strings.Contains(plain, "status started at") || strings.Contains(plain, "status finished at") {
			t.Fatalf("%s without times:\n%s", name, plain)
		}
		in.StatusStartedAt, in.StatusFinishedAt = started, finished
		got := renderProfileInspection(in, 1<<20).Body
		want := "status: \"done\"\nstatus started at: \"" + started + "\"\nstatus finished at: \"" + finished + "\"\n"
		if !strings.Contains(got, want) {
			t.Fatalf("%s with times:\n%s", name, got)
		}
		in.StatusFinishedAt = ""
		running := renderProfileInspection(in, 1<<20).Body
		if !strings.Contains(running, "status started at: \""+started+"\"\n") || strings.Contains(running, "status finished at") {
			t.Fatalf("%s started only:\n%s", name, running)
		}
	}
}

// The tool passes tools.extension.profile_info.allow_cross_profile_detail to both inspections as
// the settings hold it, false by default.
func TestProfileInfoPassesAllowCrossProfileDetail(t *testing.T) {
	for _, allow := range []bool{false, true} {
		settings := profileInfoTestSettings()
		settings.AllowCrossProfileDetail = allow
		inspector := &fakeProfileInspector{inspection: ownProfileInspection(), subagent: subagentRenderInspection()}
		tool := newProfileInfoTestTool(t, settings, inspector)
		profileV2(t, tool, `{"profile":"other/dev/reviewer"}`, tools.ExecutionContext{})
		profileV2(t, tool, `{"profile":"other/dev/reviewer","subagent":"sub_0123abcd"}`, tools.ExecutionContext{})
		if len(inspector.requests) != 1 || len(inspector.subagentRequests) != 1 || inspector.requests[0].AllowCrossProfileDetail != allow || inspector.subagentRequests[0].AllowCrossProfileDetail != allow {
			t.Fatalf("allow=%v: requests %+v, subagent requests %+v", allow, inspector.requests, inspector.subagentRequests)
		}
	}
}
