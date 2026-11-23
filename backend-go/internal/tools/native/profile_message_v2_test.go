package native

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// v2Settings are the profile_message settings of the session release of workspace app, profile
// dev/coder, which may reach the workspaces reports and remote.
func v2Settings() sessionfs.NativeProfileMessageSettings {
	settings := profileMessageSettings()
	settings.Caller = sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/coder"}
	settings.Workspaces = []string{"reports", "remote"}
	return settings
}

var v2Targets = []string{"dev/reviewer", "review/security"}

// callV2 sends "hi" to profile under the v2 result format and returns the model text.
func callV2(t *testing.T, settings sessionfs.NativeProfileMessageSettings, messenger ProfileMessenger, profile string) string {
	t.Helper()
	output, _ := callV2Meta(t, settings, messenger, profile)
	return output
}

// callV2Meta is callV2 that also returns the call's meta.
func callV2Meta(t *testing.T, settings sessionfs.NativeProfileMessageSettings, messenger ProfileMessenger, profile string) (string, tools.ToolMeta) {
	t.Helper()
	tool, err := NewProfileMessageTool(settings, v2Targets, messenger, nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	arguments, _ := json.Marshal(map[string]string{"profile": profile, "message": "hi"})
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_1", "name": "profile_message", "arguments": string(arguments)})
	raw, meta, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, tools.ExecutionContext{SessionKey: "release\x00dev/coder"})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	var got tools.ToolMeta
	if meta != nil {
		got = *meta
	}
	return item.Output, got
}

// The five address forms of the workspace layout reach the messenger as a session reference
// (empty for the calling session, bare for another session of the workspace, qualified for another
// workspace) and a <category>/<profile>; the answer names the profile by its canonical address.
func TestProfileMessageV2AddressForms(t *testing.T) {
	for name, test := range map[string]struct {
		profile, session, target, label string
	}{
		"category and name, dev":     {"dev/reviewer", "", "dev/reviewer", "local:app/release/dev/reviewer"},
		"category and name":          {"review/security", "", "review/security", "local:app/release/review/security"},
		"workspace led":              {"reports/daily/review/auditor", "reports:daily", "review/auditor", "local:reports/daily/review/auditor"},
		"own workspace led":          {"app/release/review/security", "", "review/security", "local:app/release/review/security"},
		"own workspace led, other":   {"app/nightly/review/security", "nightly", "review/security", "local:app/nightly/review/security"},
		"own session spelled out":    {"release/review/security", "", "review/security", "local:app/release/review/security"},
		"own workspace and session":  {"local:app/release/dev/reviewer", "", "dev/reviewer", "local:app/release/dev/reviewer"},
		"another session":            {"nightly/review/security", "nightly", "review/security", "local:app/nightly/review/security"},
		"own workspace, other":       {"local:app/nightly/review/security", "nightly", "review/security", "local:app/nightly/review/security"},
		"another workspace":          {"local:reports/daily/review/auditor", "reports:daily", "review/auditor", "local:reports/daily/review/auditor"},
		"workspace named remote":     {"local:remote/main/dev/x", "remote:main", "dev/x", "local:remote/main/dev/x"},
		"session named like a scope": {"local/review/security", "local", "review/security", "local:app/local/review/security"},
	} {
		t.Run(name, func(t *testing.T) {
			messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "answer", nil }}
			output, meta := callV2Meta(t, v2Settings(), messenger, test.profile)
			if messenger.request.Session != test.session || messenger.target != test.target {
				t.Fatalf("session %q target %q, want %q %q: %s", messenger.request.Session, messenger.target, test.session, test.target, output)
			}
			if output != "{}\nanswer" || meta.Summary != "Profile "+test.label+" answered" {
				t.Fatalf("result does not carry the canonical label %s: %s", test.label, output)
			}
		})
	}
}

// An address that is none of the forms (the bare name and the profile: prefix are none) is
// invalid_profile_ref, whose text lists the forms; the messenger is never reached. This includes
// every old colon form.
func TestProfileMessageV2InvalidAddresses(t *testing.T) {
	for _, profile := range []string{
		"reports:daily/review/auditor",
		"local:reports:daily/review/auditor",
		"local:remote:main/dev/x",
		"local:reports/daily/auditor",
		"local:reports/daily/review/auditor/x",
		"reviewer",
		"local:reports",
		"local:reports/daily",
		"local:a/b/c",
		"a/b/c/d/e",
		"../review/security",
		"release/../security",
		"dev/coder\x00",
		"dev//coder",
		"profile:security",
		"profile:review/security",
		"profile:release/review/security",
		"profile:local:app/release/dev/reviewer",
		"profile:dev//reviewer",
		"profile:../security",
	} {
		messenger := &fakeMessenger{reply: func(context.Context) (string, error) { t.Fatal("messenger called"); return "", nil }}
		output := callV2(t, v2Settings(), messenger, profile)
		code, msg := v2Error(t, output)
		if code != "invalid_profile_ref" {
			t.Errorf("%q: output = %s", profile, output)
		}
		for _, want := range []string{"<category>/<name>", "<workspace>/<session>/<category>/<name>", "local:<workspace>/<session>/<category>/<name>", "remote:<binding>/<session>/<category>/<name>"} {
			if !strings.Contains(msg, want) {
				t.Errorf("%q: message lacks %q: %s", profile, want, output)
			}
		}
		if strings.Contains(msg, "profile:") {
			t.Errorf("%q: message names the removed profile: prefix: %s", profile, output)
		}
	}
}

// A profile of the calling session that the session does not hold, and the caller itself, read
// like an unknown profile; any other session, workspace or profile is the messenger's to judge.
func TestProfileMessageV2OwnSessionTargetsAreTheSessionsProfiles(t *testing.T) {
	for _, profile := range []string{"dev/ghost", "release/dev/ghost", "app/release/dev/ghost", "local:app/release/dev/ghost", "dev/coder", "local:app/release/dev/coder"} {
		messenger := &fakeMessenger{reply: func(context.Context) (string, error) { t.Fatal("messenger called"); return "", nil }}
		if output := callV2(t, v2Settings(), messenger, profile); v2HeadOf(t, output)["error"] != "unknown_profile" {
			t.Errorf("%s: %s", profile, output)
		}
	}
	// Another session or workspace goes to the messenger, which says whether it exists.
	for _, profile := range []string{"nightly/dev/ghost", "local:reports/daily/dev/ghost", "reports/daily/dev/ghost"} {
		messenger := &fakeMessenger{prepareErr: ErrProfileUnknown}
		if output := callV2(t, v2Settings(), messenger, profile); v2HeadOf(t, output)["error"] != "unknown_profile" || messenger.target != "dev/ghost" {
			t.Errorf("%s: target %q: %s", profile, messenger.target, output)
		}
	}
}

// The description lists the forms, the profiles of the session and
// the reachable workspaces; a profile with no other profile still has a tool (it reaches by address).
func TestProfileMessageV2Description(t *testing.T) {
	tool, err := NewProfileMessageTool(v2Settings(), v2Targets, &fakeMessenger{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	text := tool.Definition.Description
	for _, want := range []string{"Profiles: dev/reviewer, review/security.", sessionfs.MessageRefForms, "Workspaces you can reach: reports, remote."} {
		if !strings.Contains(text, want) {
			t.Errorf("description lacks %q: %s", want, text)
		}
	}
	if strings.Contains(text, "accept") || strings.Contains(text, "sessions:") || strings.Contains(text, "profile:") || strings.Contains(text, "a name alone") {
		t.Errorf("description names the removed consent: %s", text)
	}
	if _, err := NewProfileMessageTool(v2Settings(), nil, &fakeMessenger{}, nil); err != nil {
		t.Errorf("v2 tool without session targets: %v", err)
	}
}
