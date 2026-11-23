package native

import (
	"context"
	"testing"
)

// The caller's tools.native.profile_message.wait_controls reaches the messenger with every
// local message (T-014 D4/D5), off unless the caller's settings turn it on.
func TestProfileMessageHandsTheCallersWaitControlsToTheMessenger(t *testing.T) {
	for _, on := range []bool{false, true} {
		settings := profileMessageSettings()
		settings.WaitControls = on
		messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
		callProfileMessage(t, settings, messenger, `{"profile":"dev/reviewer","message":"hi"}`)
		if messenger.request.WaitControls != on {
			t.Fatalf("wait_controls %v: the messenger got WaitControls %v", on, messenger.request.WaitControls)
		}
	}
}
