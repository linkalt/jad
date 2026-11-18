package app

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/webui"
)

func settingsUserLine(text, meta string) string {
	return `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}],"__agent_meta":{"settings":` + meta + `}}`
}

const lockedSettings = `{"version":1,"scope":"prepared_primary","model_ref":"SECRET_REF","provider":"openai","model":"gpt-5","mode":"normal","reasoning":{"effort":"high"}}`

// The recorded primary pair reaches user rows on every canonical read path, live and archived,
// and never an assistant row, a requested or half-pair record, or a private field.
func TestUserRowsCarryTheRecordedPrimarySelectionOnEveryReadPath(t *testing.T) {
	f := newDeliveryFixture(t)
	assistantWithPair := `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"r1","status":"completed","output":[` + deliveryText("answer") + `]},"__agent_meta":{"settings":` + lockedSettings + `}}`
	live := strings.Join([]string{
		settingsUserLine("locked q", lockedSettings),
		assistantWithPair,
		settingsUserLine("requested q", `{"version":1,"scope":"requested","provider":"openai","model":"gpt-5"}`),
		settingsUserLine("half q", `{"version":1,"scope":"prepared_primary","provider":"openai"}`),
	}, "\n") + "\n"
	if err := os.WriteFile(f.config.MessagesPath, []byte(live), 0o600); err != nil {
		t.Fatal(err)
	}
	backup := settingsUserLine("archived q", lockedSettings) + "\n"
	if err := os.WriteFile(f.config.MessagesBackupPath, []byte(backup), 0o600); err != nil {
		t.Fatal(err)
	}
	wantPair := func(label string, message webui.Message) {
		t.Helper()
		s := message.Settings
		if s == nil || s.Provider != "openai" || s.Model != "gpt-5" || s.Scope != "prepared_primary" || s.Mode != "normal" || s.Reasoning == nil || s.Reasoning.Effort != "high" {
			t.Fatalf("%s: settings = %+v, want the locked pair", label, s)
		}
	}
	noPair := func(label string, message webui.Message) {
		t.Helper()
		if s := message.Settings; s != nil && (s.Provider != "" || s.Model != "") {
			t.Fatalf("%s: settings = %+v, want no pair", label, s)
		}
	}
	for name, resolver := range map[string]*Resolver{"same resolver": f.resolver, "restarted": f.restarted(t)} {
		_, snapshot := f.snapshot(t, resolver, httpapi.SnapshotOptions{}, "", nil)
		byText := map[string]webui.Message{}
		for _, message := range snapshot.Messages {
			byText[message.Text] = message
			raw, _ := json.Marshal(message)
			if strings.Contains(string(raw), "SECRET_REF") {
				t.Fatalf("%s: private field in %s", name, raw)
			}
		}
		wantPair(name+" snapshot", byText["locked q"])
		noPair(name+" assistant", byText["answer"])
		noPair(name+" requested", byText["requested q"])
		noPair(name+" half", byText["half q"])
		locked := byText["locked q"]
		raw, err := resolver.ReadSessionMessage(context.Background(), f.location.Reference, "", locked.ID, ptr(int64(0))) // the first turn starts at the beginning
		if err != nil {
			t.Fatalf("%s: lookup: %v", name, err)
		}
		var single webui.Message
		if err := json.Unmarshal(raw, &single); err != nil {
			t.Fatal(err)
		}
		wantPair(name+" single message", single)

		response, err := resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", "")
		if err != nil {
			t.Fatal(err)
		}
		var history struct {
			Messages []webui.Message `json:"messages"`
		}
		if err := json.Unmarshal(response.Body, &history); err != nil || len(history.Messages) != 1 {
			t.Fatalf("%s: history = %s (%v)", name, response.Body, err)
		}
		wantPair(name+" history", history.Messages[0])
		raw, err = resolver.ReadSessionMessage(context.Background(), f.location.Reference, "", history.Messages[0].ID, nil)
		if err != nil {
			t.Fatalf("%s: history lookup: %v", name, err)
		}
		var detail webui.Message
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		wantPair(name+" history detail", detail)
	}
}
