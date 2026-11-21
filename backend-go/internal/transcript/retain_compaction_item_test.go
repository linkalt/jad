package transcript

import "testing"

func TestRetainCompactedTurnKeepsCompactionItems(t *testing.T) {
	compaction := []byte(`{"type":"compaction","id":"cmp_1","encrypted_content":"x"}`)
	user := []byte(`{"role":"user","content":"hi"}`)
	chatter := []byte(`{"type":"web_search_call","id":"ws_1"}`)
	turn := [][]byte{user, chatter, compaction}
	for _, turnType := range []string{"", "assistant_final"} {
		got := retainCompactedTurn(turn, CompactionOptions{TurnType: turnType}, map[string]struct{}{}, map[string]bool{})
		if len(got) != 2 || string(got[0]) != string(user) || string(got[1]) != string(compaction) {
			t.Errorf("TurnType %q retained %q, want the user and compaction items", turnType, got)
		}
	}
}
