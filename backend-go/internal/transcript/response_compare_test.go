package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func mustHexSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func withTrailingMeta(line, metaJSON string) string {
	trimmed := strings.TrimSuffix(line, "\n")
	return trimmed[:len(trimmed)-1] + `,"` + MetaField + `":` + metaJSON + "}\n"
}

func stripTrailingMetaSpaces(lineWithMeta string) string {
	needle := `,"` + MetaField + `":`
	idx := strings.Index(lineWithMeta, needle)
	if idx < 0 {
		return lineWithMeta
	}
	end := strings.LastIndexByte(lineWithMeta, '}')
	return lineWithMeta[:idx] + strings.Repeat(" ", end-idx) + lineWithMeta[end:]
}

func nestedDepthJSON(depth int) string {
	var b strings.Builder
	b.Grow(depth*2 + 8)
	for i := 0; i < depth; i++ {
		b.WriteByte('[')
	}
	b.WriteByte('1')
	for i := 0; i < depth; i++ {
		b.WriteByte(']')
	}
	return b.String()
}

func TestTurnManifestAuthoritativeHashRoundtripAndValidation(t *testing.T) {
	validAuth := strings.Repeat("a", sha256.Size*2)
	validCanon := strings.Repeat("b", sha256.Size*2)

	// Roundtrip with authoritative_line_sha256 present.
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.json")
	orig := TurnManifest{
		SchemaVersion:           1,
		TurnID:                  "turn-rt",
		Status:                  "committing",
		ItemCount:               1,
		NextSequence:            1,
		ResponseID:              "resp_rt",
		CanonicalLineSHA256:     validCanon,
		AuthoritativeLineSHA256: validAuth,
	}
	raw, err := json.Marshal(orig)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"authoritative_line_sha256":"`+validAuth+`"`) {
		t.Fatalf("marshaled manifest missing authoritative_line_sha256: %s", raw)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readTurnManifest(path)
	if err != nil {
		t.Fatalf("readTurnManifest valid: %v", err)
	}
	if got != orig {
		t.Fatalf("roundtrip = %+v, want %+v", got, orig)
	}

	// Legacy manifest without authoritative_line_sha256, plus additive unknown fields.
	legacyJSON := fmt.Sprintf(`{"schema_version":1,"turn_id":"turn-leg","status":"committed","item_count":0,"next_sequence":0,"canonical_line_sha256":%q,"future_field":123}`, validCanon)
	if err := os.WriteFile(path, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	gotLegacy, err := readTurnManifest(path)
	if err != nil {
		t.Fatalf("readTurnManifest legacy: %v", err)
	}
	if gotLegacy.AuthoritativeLineSHA256 != "" || gotLegacy.CanonicalLineSHA256 != validCanon {
		t.Fatalf("legacy manifest = %+v", gotLegacy)
	}

	// Malformed present authoritative_line_sha256 must be rejected, never treated as absent.
	badValues := []struct {
		name string
		val  string
	}{
		{"empty-string", `""`},
		{"null", `null`},
		{"number", `123`},
		{"bool", `true`},
		{"array", `[]`},
		{"object", `{}`},
		{"short-hex", `"` + strings.Repeat("a", 63) + `"`},
		{"long-hex", `"` + strings.Repeat("a", 65) + `"`},
		{"uppercase-hex", `"` + strings.Repeat("A", 64) + `"`},
		{"non-hex", `"` + strings.Repeat("z", 64) + `"`},
	}
	for _, tc := range badValues {
		t.Run(tc.name, func(t *testing.T) {
			badJSON := fmt.Sprintf(`{"schema_version":1,"turn_id":"turn-bad","status":"committing","item_count":0,"next_sequence":0,"canonical_line_sha256":%q,"authoritative_line_sha256":%s}`, validCanon, tc.val)
			if err := os.WriteFile(path, []byte(badJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readTurnManifest(path); err == nil {
				t.Fatalf("expected error for malformed authoritative_line_sha256=%s", tc.val)
			}
		})
	}
}

func TestCommitPersistsAuthoritativeHashBeforeAppendAndInObserver(t *testing.T) {
	root := t.TempDir()
	journal, store := newTestTurnStore(t, root, DurabilityStrict, ResponseMetadataMinimal)
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}`
	completed := []byte(`{"type":"response.completed","session_turn":1,"session_step":2,"response":{"id":"resp_auth","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}}`)
	// Independent expected rendered line bytes for this metadata-off commit fixture:
	// compact writer-shaped JSON with no __agent_meta and no removable outer-brace whitespace,
	// so its direct SHA-256 is both the expected full hash and expected authoritative hash.
	wantFinalBytes := []byte(`{"type":"response.completed","session_turn":1,"session_step":2,"response":{"id":"resp_auth","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}}` + "\n")
	wantFull := mustHexSHA256(wantFinalBytes)
	wantAuth := wantFull

	turn, err := store.BeginTurn("turn-auth-commit")
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
		t.Fatal(err)
	}

	// Block append with a directory at messages.jsonl to inspect manifest durability
	// right before journal append.
	if err := os.Mkdir(journal.path, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := turn.Commit(completed); err == nil {
		t.Fatal("expected commit failure when messages.jsonl is a directory")
	}
	turnDir := filepath.Join(root, "staging", "turn-auth-commit")
	preAppendManifest := readManifestFile(t, filepath.Join(turnDir, manifestFilename))
	finalBytes, err := os.ReadFile(filepath.Join(turnDir, finalFilename))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(finalBytes, wantFinalBytes) {
		t.Fatalf("final.jsonl = %q, want %q", finalBytes, wantFinalBytes)
	}
	if preAppendManifest.Status != "committing" || preAppendManifest.CanonicalLineSHA256 != wantFull || preAppendManifest.AuthoritativeLineSHA256 != wantAuth {
		t.Fatalf("pre-append manifest = %+v, want full=%s auth=%s", preAppendManifest, wantFull, wantAuth)
	}
	_ = turn.Close()
	if err := os.Remove(journal.path); err != nil {
		t.Fatal(err)
	}

	// Also verify live commit path with observer before staging removal.
	journal2, store2 := newTestTurnStore(t, t.TempDir(), DurabilityStrict, ResponseMetadataMinimal)
	turn2, err := store2.BeginTurn("turn-auth-observer")
	if err != nil {
		t.Fatal(err)
	}
	if err := turn2.StageOutputItem(outputItemEvent(0, item)); err != nil {
		t.Fatal(err)
	}
	turn2Dir := filepath.Join(filepath.Dir(journal2.path), "staging", "turn-auth-observer")
	var observedManifest TurnManifest
	res, err := turn2.CommitWithObserver(completed, func(commit CommitResult) {
		observedManifest = readManifestFile(t, filepath.Join(turn2Dir, manifestFilename))
		if commit.LineHash != wantFull || commit.Bytes != int64(len(wantFinalBytes)) || commit.AlreadyPresent {
			t.Errorf("unexpected commit result in observer: %+v", commit)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if observedManifest.Status != "committed" || observedManifest.CanonicalLineSHA256 != wantFull || observedManifest.AuthoritativeLineSHA256 != wantAuth {
		t.Fatalf("observer manifest = %+v, want committed full=%s auth=%s", observedManifest, wantFull, wantAuth)
	}
	if res.LineHash != wantFull || res.Bytes != int64(len(wantFinalBytes)) {
		t.Fatalf("commit result = %+v", res)
	}

	// Observer panic leaves committed manifest (with AuthoritativeLineSHA256) retained;
	// subsequent Recover() removes it cleanly using the authoritative digest.
	journal3, store3 := newTestTurnStore(t, t.TempDir(), DurabilityStrict, ResponseMetadataMinimal)
	turn3, err := store3.BeginTurn("turn-auth-panic")
	if err != nil {
		t.Fatal(err)
	}
	if err := turn3.StageOutputItem(outputItemEvent(0, item)); err != nil {
		t.Fatal(err)
	}
	if _, err := turn3.CommitWithObserver(completed, func(CommitResult) { panic("ui failure") }); err != nil {
		t.Fatal(err)
	}
	turn3Dir := filepath.Join(filepath.Dir(journal3.path), "staging", "turn-auth-panic")
	retainedManifest := readManifestFile(t, filepath.Join(turn3Dir, manifestFilename))
	if retainedManifest.Status != "committed" || retainedManifest.CanonicalLineSHA256 != wantFull || retainedManifest.AuthoritativeLineSHA256 != wantAuth {
		t.Fatalf("retained manifest after panic = %+v", retainedManifest)
	}
	report, err := store3.Recover()
	if err != nil {
		t.Fatal(err)
	}
	if report.CommittedTurns != 1 || report.RemovedTurns != 1 || len(report.Errors) != 0 {
		t.Fatalf("recovery after observer panic = %+v", report)
	}
}

func TestLiveCommitResponseNeutralTailDedupeAndResult(t *testing.T) {
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"tail answer"}]}`
	completed := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_tail","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"tail answer"}]}]}}`)

	// Obtain exact canonical line produced by Commit.
	probeRoot := t.TempDir()
	probeJournal, probeStore := newTestTurnStore(t, probeRoot, DurabilityProcess, ResponseMetadataMinimal)
	probeTurn, err := probeStore.BeginTurn("turn-probe")
	if err != nil {
		t.Fatal(err)
	}
	if err := probeTurn.StageOutputItem(outputItemEvent(0, item)); err != nil {
		t.Fatal(err)
	}
	if _, err := probeTurn.Commit(completed); err != nil {
		t.Fatal(err)
	}
	candidateBytes, err := os.ReadFile(probeJournal.path)
	if err != nil {
		t.Fatal(err)
	}
	candidateHash := mustHexSHA256(candidateBytes)
	candidateLen := int64(len(candidateBytes))
	candidateStr := string(candidateBytes)

	oversizedMeta := `{"ui":{"version":1,"turn_id":"t1"},"blob":"` + strings.Repeat("m", 80*1024) + `"}`
	cases := []struct {
		name     string
		tailLine string
	}{
		{name: "exact-no-meta", tailLine: candidateStr},
		{name: "with-valid-meta", tailLine: withTrailingMeta(candidateStr, `{"stored_at":"2026-11-17T01:02:03.456Z","ui":{"version":1,"turn_id":"t1"}}`)},
		{name: "wrong-shape-meta-array", tailLine: withTrailingMeta(candidateStr, `["bad"]`)},
		{name: "wrong-shape-meta-null", tailLine: withTrailingMeta(candidateStr, `null`)},
		{name: "unknown-version-meta", tailLine: withTrailingMeta(candidateStr, `{"version":99,"ui":{"version":99,"turn_id":"t1"}}`)},
		{name: "oversized-meta-over-64KiB", tailLine: withTrailingMeta(candidateStr, oversizedMeta)},
		{name: "stripped-spaces", tailLine: stripTrailingMetaSpaces(withTrailingMeta(candidateStr, `{"ui":{"version":1,"turn_id":"t1"}}`))},
		{name: "actual-strip-local-meta-only", tailLine: func() string {
			p := filepath.Join(t.TempDir(), "strip.jsonl")
			if err := os.WriteFile(p, []byte(withTrailingMeta(candidateStr, `{"stored_at":"2026-11-17T01:02:03.456Z","ui":{"version":1,"turn_id":"t1"}}`)), 0o600); err != nil {
				t.Fatal(err)
			}
			counts, err := StripLocalFields(p, true, true)
			if err != nil || counts.Meta != 1 {
				t.Fatalf("StripLocalFields = %+v, %v", counts, err)
			}
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}()},
		{name: "escaped-meta-key", tailLine: strings.TrimSuffix(candidateStr, "}\n") + `,"\u005f_agent_meta":{"a":1}}` + "\n"},
		{name: "short-outer-spaces", tailLine: strings.TrimSuffix(candidateStr, "}\n") + `  }` + "\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
			userLine := `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}` + "\n"
			initial := userLine + tc.tailLine
			if err := os.WriteFile(journal.path, []byte(initial), 0o600); err != nil {
				t.Fatal(err)
			}

			turn, err := store.BeginTurn("turn-dedupe")
			if err != nil {
				t.Fatal(err)
			}
			if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
				t.Fatal(err)
			}
			res, err := turn.Commit(completed)
			if err != nil {
				t.Fatal(err)
			}
			if !res.AlreadyPresent {
				t.Fatalf("expected AlreadyPresent=true for %s", tc.name)
			}
			if res.LineHash != candidateHash || res.Bytes != candidateLen {
				t.Fatalf("CommitResult = %+v, want candidate hash=%s bytes=%d (not stored len=%d)", res, candidateHash, candidateLen, len(tc.tailLine))
			}
			gotTranscript, err := os.ReadFile(journal.path)
			if err != nil {
				t.Fatal(err)
			}
			if string(gotTranscript) != initial {
				t.Fatalf("transcript modified on AlreadyPresent=%v", res.AlreadyPresent)
			}
		})
	}

	// Earlier matching response followed by a different complete record must NOT suppress live append.
	t.Run("non-tail-match-does-not-suppress-live-commit", func(t *testing.T) {
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		otherLine := `{"type":"message","role":"user","content":[{"type":"input_text","text":"next turn"}]}` + "\n"
		initial := withTrailingMeta(candidateStr, `{"ui":{"version":1,"turn_id":"t1"}}`) + otherLine
		if err := os.WriteFile(journal.path, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		turn, err := store.BeginTurn("turn-nontail")
		if err != nil {
			t.Fatal(err)
		}
		if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
			t.Fatal(err)
		}
		res, err := turn.Commit(completed)
		if err != nil {
			t.Fatal(err)
		}
		if res.AlreadyPresent || res.LineHash != candidateHash || res.Bytes != candidateLen {
			t.Fatalf("unexpected commit result: %+v", res)
		}
		gotTranscript, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotTranscript) != initial+candidateStr {
			t.Fatalf("expected append after non-tail match, got %q", gotTranscript)
		}
	})

	// Authoritative difference at tail must NOT be skipped.
	t.Run("authoritative-diff-appends", func(t *testing.T) {
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		differentTail := strings.Replace(candidateStr, `"resp_tail"`, `"resp_other"`, 1)
		if err := os.WriteFile(journal.path, []byte(differentTail), 0o600); err != nil {
			t.Fatal(err)
		}
		turn, err := store.BeginTurn("turn-diff")
		if err != nil {
			t.Fatal(err)
		}
		if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
			t.Fatal(err)
		}
		res, err := turn.Commit(completed)
		if err != nil {
			t.Fatal(err)
		}
		if res.AlreadyPresent {
			t.Fatal("expected AlreadyPresent=false when authoritative response differs")
		}
		gotTranscript, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotTranscript) != differentTail+candidateStr {
			t.Fatalf("expected candidate appended, got %q", gotTranscript)
		}
	})
}

func TestRecoverNewAuthoritativeIdentityMatrix(t *testing.T) {
	base := `{"type":"response.completed","session_turn":2,"response":{"id":"resp_m","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}}` + "\n"
	withMeta := withTrailingMeta(base, `{"ui":{"version":1,"turn_id":"t_new"}}`)
	withOtherMeta := withTrailingMeta(base, `{"ui":{"version":1,"turn_id":"t_other"},"extra":"`+strings.Repeat("x", 70*1024)+`"}`)
	stripped := stripTrailingMetaSpaces(withMeta)
	changedAuth := strings.Replace(withMeta, `"answer"`, `"tampered"`, 1)

	// base is compact no-meta JSON with no removable outer-brace whitespace,
	// so its direct SHA-256 is the independent authoritative digest.
	baseAuthHex := mustHexSHA256([]byte(base))

	t.Run("final-exists-full-and-auth-match-appends-and-cleans", func(t *testing.T) {
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		turnDir := filepath.Join(root, "staging", "turn-ok")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion:           1,
			TurnID:                  "turn-ok",
			Status:                  "committing",
			CanonicalLineSHA256:     mustHexSHA256([]byte(withMeta)),
			AuthoritativeLineSHA256: baseAuthHex,
		}, []byte(withMeta))

		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.CommittedTurns != 1 || report.RemovedTurns != 1 || report.RetainedTurns != 0 || len(report.Errors) != 0 {
			t.Fatalf("unexpected report: %+v", report)
		}
		got, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != withMeta {
			t.Fatalf("transcript = %q, want %q", got, withMeta)
		}
		if _, err := os.Stat(turnDir); !os.IsNotExist(err) {
			t.Fatalf("turnDir still exists: %v", err)
		}
	})

	t.Run("final-exists-optional-only-full-mismatch-with-auth-match-dedupes-and-updates", func(t *testing.T) {
		for _, transcriptCopy := range []string{base, withOtherMeta, stripped} {
			root := t.TempDir()
			journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
			if err := os.WriteFile(journal.path, []byte(transcriptCopy), 0o600); err != nil {
				t.Fatal(err)
			}
			turnDir := filepath.Join(root, "staging", "turn-opt-mismatch")
			if err := os.MkdirAll(turnDir, 0o755); err != nil {
				t.Fatal(err)
			}
			// CanonicalLineSHA256 disagrees (old no-meta hash), AuthoritativeLineSHA256 matches staged withMeta.
			writeRecoveryFixture(t, turnDir, TurnManifest{
				SchemaVersion:           1,
				TurnID:                  "turn-opt-mismatch",
				Status:                  "committing",
				CanonicalLineSHA256:     mustHexSHA256([]byte(base)),
				AuthoritativeLineSHA256: baseAuthHex,
			}, []byte(withMeta))

			report, err := store.Recover()
			if err != nil {
				t.Fatal(err)
			}
			if report.CommittedTurns != 1 || report.RemovedTurns != 1 || len(report.Errors) != 0 {
				t.Fatalf("unexpected report: %+v", report)
			}
			got, err := os.ReadFile(journal.path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != transcriptCopy {
				t.Fatalf("recovery duplicated neutral-equivalent transcript line")
			}
		}
	})

	t.Run("final-exists-authoritative-change-rejected-even-with-matching-optional", func(t *testing.T) {
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		turnDir := filepath.Join(root, "staging", "turn-auth-bad")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion:           1,
			TurnID:                  "turn-auth-bad",
			Status:                  "committing",
			CanonicalLineSHA256:     mustHexSHA256([]byte(withMeta)),
			AuthoritativeLineSHA256: baseAuthHex,
		}, []byte(changedAuth))

		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.RetainedTurns != 1 || len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "authoritative hash does not match") {
			t.Fatalf("expected authoritative hash mismatch error, got %+v", report)
		}
		// Original manifest target must not be overwritten.
		m := readManifestFile(t, filepath.Join(turnDir, manifestFilename))
		if m.AuthoritativeLineSHA256 != baseAuthHex {
			t.Fatalf("manifest authoritative hash overwritten: %+v", m)
		}
		if _, err := os.Stat(journal.path); !os.IsNotExist(err) {
			t.Fatalf("journal unexpectedly created/modified: %v", err)
		}
	})

	t.Run("final-exists-disagreeing-required-auth-rejected-even-when-canonical-full-matches", func(t *testing.T) {
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		turnDir := filepath.Join(root, "staging", "turn-canon-bypass")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Canonical matches changedAuth exactly, but AuthoritativeLineSHA256 requires baseAuthHex!
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion:           1,
			TurnID:                  "turn-canon-bypass",
			Status:                  "committing",
			CanonicalLineSHA256:     mustHexSHA256([]byte(changedAuth)),
			AuthoritativeLineSHA256: baseAuthHex,
		}, []byte(changedAuth))

		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.RetainedTurns != 1 || len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "authoritative hash does not match") {
			t.Fatalf("canonical full hash bypassed authoritative target: %+v", report)
		}
		if _, err := os.Stat(turnDir); err != nil {
			t.Fatalf("turnDir removed on failure: %v", err)
		}
		if _, err := os.Stat(journal.path); !os.IsNotExist(err) {
			t.Fatalf("journal created on failure: %v", err)
		}
	})

	t.Run("final-exists-torn-boundary-rejected-even-when-canonical-full-matches", func(t *testing.T) {
		root := t.TempDir()
		_, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		turnDir := filepath.Join(root, "staging", "turn-torn")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		torn := []byte(`{"type":"response.completed","response":{"id":"r_torn"` + "\n")
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion:           1,
			TurnID:                  "turn-torn",
			Status:                  "committing",
			CanonicalLineSHA256:     mustHexSHA256(torn),
			AuthoritativeLineSHA256: baseAuthHex,
		}, torn)
		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.RetainedTurns != 1 || len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "cannot prove authoritative response hash") {
			t.Fatalf("torn boundary bypassed authoritative requirement: %+v", report)
		}
	})

	t.Run("final-exists-unsupported-shape-rejected-even-when-canonical-full-matches", func(t *testing.T) {
		root := t.TempDir()
		_, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		turnDir := filepath.Join(root, "staging", "turn-unsup")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		nonResponse := []byte(`{"type":"message","role":"assistant","content":[]}` + "\n")
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion:           1,
			TurnID:                  "turn-unsup",
			Status:                  "committing",
			CanonicalLineSHA256:     mustHexSHA256(nonResponse),
			AuthoritativeLineSHA256: baseAuthHex,
		}, nonResponse)

		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.RetainedTurns != 1 || len(report.Errors) != 1 || !strings.Contains(report.Errors[0], "cannot prove authoritative response hash") {
			t.Fatalf("unsupported final record bypassed authoritative requirement: %+v", report)
		}
		if _, err := os.Stat(turnDir); err != nil {
			t.Fatalf("turnDir removed on failure: %v", err)
		}
	})

	t.Run("final-exists-io-error-retains", func(t *testing.T) {
		root := t.TempDir()
		_, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		turnDir := filepath.Join(root, "staging", "turn-io")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion:           1,
			TurnID:                  "turn-io",
			Status:                  "committing",
			AuthoritativeLineSHA256: baseAuthHex,
		}, nil)
		if err := os.Mkdir(filepath.Join(turnDir, finalFilename), 0o755); err != nil {
			t.Fatal(err)
		}
		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.RetainedTurns != 1 || len(report.Errors) != 1 {
			t.Fatalf("expected retained turn on I/O error: %+v", report)
		}
	})

	t.Run("final-absent-committed-new-auth-variants", func(t *testing.T) {
		userLine := `{"type":"message","role":"user","content":[{"type":"input_text","text":"follow-up"}]}` + "\n"
		for _, tc := range []struct {
			name       string
			transcript string
			canonHash  string
			wantRemove bool
		}{
			{name: "tail-no-meta", transcript: base, canonHash: mustHexSHA256([]byte(withMeta)), wantRemove: true},
			{name: "tail-different-valid-meta", transcript: withTrailingMeta(base, `{"stored_at":"2026-11-17T02:03:04.567Z","ui":{"version":1,"turn_id":"t_diff"}}`), canonHash: mustHexSHA256([]byte(withMeta)), wantRemove: true},
			{name: "tail-oversized-meta", transcript: withOtherMeta, canonHash: mustHexSHA256([]byte(withMeta)), wantRemove: true},
			{name: "tail-stripped", transcript: stripped, canonHash: mustHexSHA256([]byte(withMeta)), wantRemove: true},
			{name: "followed-by-later-write", transcript: withOtherMeta + userLine, canonHash: mustHexSHA256([]byte(withMeta)), wantRemove: true},
			{name: "wrong-authority-retained", transcript: changedAuth, canonHash: mustHexSHA256([]byte(withMeta)), wantRemove: false},
			{name: "canonical-match-does-not-bypass-conflicting-auth", transcript: changedAuth, canonHash: mustHexSHA256([]byte(changedAuth)), wantRemove: false},
			{name: "nested-lookalike-unrelated-line", transcript: `{"type":"message","role":"user","payload":{"type":"response.completed","response":{"id":"resp_m"}}}` + "\n", canonHash: mustHexSHA256([]byte(withMeta)), wantRemove: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
				if err := os.WriteFile(journal.path, []byte(tc.transcript), 0o600); err != nil {
					t.Fatal(err)
				}
				turnDir := filepath.Join(root, "staging", "turn-fa")
				if err := os.MkdirAll(turnDir, 0o755); err != nil {
					t.Fatal(err)
				}
				writeRecoveryFixture(t, turnDir, TurnManifest{
					SchemaVersion:           1,
					TurnID:                  "turn-fa",
					Status:                  "committed",
					CanonicalLineSHA256:     tc.canonHash,
					AuthoritativeLineSHA256: baseAuthHex,
				}, nil)
				report, err := store.Recover()
				if err != nil {
					t.Fatal(err)
				}
				if tc.wantRemove {
					if report.RemovedTurns != 1 || report.RetainedTurns != 0 || len(report.Errors) != 0 {
						t.Fatalf("expected removal, got %+v", report)
					}
					if _, err := os.Stat(turnDir); !os.IsNotExist(err) {
						t.Fatalf("turnDir still exists: %v", err)
					}
				} else {
					if report.RetainedTurns != 1 || report.RemovedTurns != 0 || len(report.Errors) != 1 {
						t.Fatalf("expected retention with error, got %+v", report)
					}
					if _, err := os.Stat(turnDir); err != nil {
						t.Fatalf("turnDir removed unexpectedly: %v", err)
					}
				}
			})
		}
	})
}

func TestRecoverLegacyCompatibilityAndNeutralFallback(t *testing.T) {
	base := `{"type":"response.completed","session_turn":1,"response":{"id":"resp_leg","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"legacy"}]}]}}` + "\n"
	withMeta := withTrailingMeta(base, `{"stored_at":"2026-11-17T01:02:03.456Z","ui":{"version":1,"turn_id":"t_leg"}}`)
	stripped := stripTrailingMetaSpaces(withMeta)
	changedAuth := strings.Replace(withMeta, `"legacy"`, `"modified"`, 1)
	nonResponse := `{"type":"message","role":"assistant","content":[]}` + "\n"
	nonResponseWithMeta := withTrailingMeta(nonResponse, `{"stored_at":"2026-11-17T01:02:03.456Z"}`)

	t.Run("legacy-final-exists-exact-dedupes-neutrally-against-meta-transcript", func(t *testing.T) {
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		if err := os.WriteFile(journal.path, []byte(stripped), 0o600); err != nil {
			t.Fatal(err)
		}
		turnDir := filepath.Join(root, "staging", "turn-leg-exact")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion:       1,
			TurnID:              "turn-leg-exact",
			Status:              "committing",
			CanonicalLineSHA256: mustHexSHA256([]byte(base)),
		}, []byte(base))

		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.CommittedTurns != 1 || report.RemovedTurns != 1 || len(report.Errors) != 0 {
			t.Fatalf("unexpected report: %+v", report)
		}
		got, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != stripped {
			t.Fatalf("legacy response duplicated stripped line: %q", got)
		}
	})

	t.Run("legacy-final-exists-optional-mismatch-allowed-only-when-neutral-equals-canonical", func(t *testing.T) {
		// Staged final has metadata, legacy manifest has no-meta canonical hash -> accepted.
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		if err := os.WriteFile(journal.path, []byte(base), 0o600); err != nil {
			t.Fatal(err)
		}
		turnDir := filepath.Join(root, "staging", "turn-leg-meta")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion:       1,
			TurnID:              "turn-leg-meta",
			Status:              "committing",
			CanonicalLineSHA256: mustHexSHA256([]byte(base)),
		}, []byte(withMeta))

		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.CommittedTurns != 1 || report.RemovedTurns != 1 || len(report.Errors) != 0 {
			t.Fatalf("unexpected report: %+v", report)
		}
		got, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != base {
			t.Fatalf("transcript modified: %q", got)
		}

		// Changed authoritative content on legacy manifest (even without authoritative_line_sha256) MUST fail.
		root2 := t.TempDir()
		_, store2 := newTestTurnStore(t, root2, DurabilityProcess, ResponseMetadataMinimal)
		turnDir2 := filepath.Join(root2, "staging", "turn-leg-tamper")
		if err := os.MkdirAll(turnDir2, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir2, TurnManifest{
			SchemaVersion:       1,
			TurnID:              "turn-leg-tamper",
			Status:              "committing",
			CanonicalLineSHA256: mustHexSHA256([]byte(base)),
		}, []byte(changedAuth))
		report2, err := store2.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report2.RetainedTurns != 1 || len(report2.Errors) != 1 || !strings.Contains(report2.Errors[0], "hash does not match") {
			t.Fatalf("tampered legacy staged file was accepted: %+v", report2)
		}

		// Unsupported non-response record with canonical mismatch MUST fail (exact only).
		root3 := t.TempDir()
		_, store3 := newTestTurnStore(t, root3, DurabilityProcess, ResponseMetadataMinimal)
		turnDir3 := filepath.Join(root3, "staging", "turn-leg-nonresp")
		if err := os.MkdirAll(turnDir3, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir3, TurnManifest{
			SchemaVersion:       1,
			TurnID:              "turn-leg-nonresp",
			Status:              "committing",
			CanonicalLineSHA256: mustHexSHA256([]byte(nonResponse)),
		}, []byte(nonResponseWithMeta))
		report3, err := store3.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report3.RetainedTurns != 1 || len(report3.Errors) != 1 {
			t.Fatalf("non-response legacy mismatch should fail: %+v", report3)
		}
	})

	t.Run("legacy-final-absent-committed", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			transcript string
			canonHash  string
			wantRemove bool
		}{
			{name: "exact-non-response", transcript: nonResponse, canonHash: mustHexSHA256([]byte(nonResponse)), wantRemove: true},
			{name: "non-response-with-meta-stays-exact-and-fails", transcript: nonResponseWithMeta, canonHash: mustHexSHA256([]byte(nonResponse)), wantRemove: false},
			{name: "response-with-meta-matches-old-no-meta-hash", transcript: withMeta, canonHash: mustHexSHA256([]byte(base)), wantRemove: true},
			{name: "response-stripped-matches-old-no-meta-hash", transcript: stripped, canonHash: mustHexSHA256([]byte(base)), wantRemove: true},
			{name: "response-changed-authority-fails", transcript: changedAuth, canonHash: mustHexSHA256([]byte(base)), wantRemove: false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()
				journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
				if err := os.WriteFile(journal.path, []byte(tc.transcript), 0o600); err != nil {
					t.Fatal(err)
				}
				turnDir := filepath.Join(root, "staging", "turn-leg-fa")
				if err := os.MkdirAll(turnDir, 0o755); err != nil {
					t.Fatal(err)
				}
				writeRecoveryFixture(t, turnDir, TurnManifest{
					SchemaVersion:       1,
					TurnID:              "turn-leg-fa",
					Status:              "committed",
					CanonicalLineSHA256: tc.canonHash,
				}, nil)
				report, err := store.Recover()
				if err != nil {
					t.Fatal(err)
				}
				if tc.wantRemove {
					if report.RemovedTurns != 1 || len(report.Errors) != 0 {
						t.Fatalf("expected removal, got %+v", report)
					}
				} else {
					if report.RetainedTurns != 1 || len(report.Errors) != 1 {
						t.Fatalf("expected retention, got %+v", report)
					}
				}
			})
		}
	})

	t.Run("legacy-early-crash-no-hashes", func(t *testing.T) {
		// Supported response with no hashes recovers neutrally without duplicating stripped copy.
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		if err := os.WriteFile(journal.path, []byte(stripped), 0o600); err != nil {
			t.Fatal(err)
		}
		turnDir := filepath.Join(root, "staging", "turn-early-resp")
		if err := os.MkdirAll(turnDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir, TurnManifest{
			SchemaVersion: 1,
			TurnID:        "turn-early-resp",
			Status:        "committing",
		}, []byte(base))
		report, err := store.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report.CommittedTurns != 1 || report.RemovedTurns != 1 || len(report.Errors) != 0 {
			t.Fatalf("unexpected report: %+v", report)
		}
		got, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != stripped {
			t.Fatalf("early-crash response duplicated transcript: %q", got)
		}

		// Non-response with no hashes remains exact.
		root2 := t.TempDir()
		journal2, store2 := newTestTurnStore(t, root2, DurabilityProcess, ResponseMetadataMinimal)
		if err := os.WriteFile(journal2.path, []byte(nonResponseWithMeta), 0o600); err != nil {
			t.Fatal(err)
		}
		turnDir2 := filepath.Join(root2, "staging", "turn-early-nonresp")
		if err := os.MkdirAll(turnDir2, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, turnDir2, TurnManifest{
			SchemaVersion: 1,
			TurnID:        "turn-early-nonresp",
			Status:        "committing",
		}, []byte(nonResponse))
		report2, err := store2.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if report2.CommittedTurns != 1 || len(report2.Errors) != 0 {
			t.Fatalf("unexpected report2: %+v", report2)
		}
		got2, err := os.ReadFile(journal2.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got2) != nonResponseWithMeta+nonResponse {
			t.Fatalf("non-response should use exact route, got %q", got2)
		}
	})

	t.Run("no-final-and-no-usable-identity-retained-cleanly", func(t *testing.T) {
		for _, status := range []string{"streaming", "ready", "committing", "committed", "failed"} {
			root := t.TempDir()
			journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
			turnDir := filepath.Join(root, "staging", "turn-empty")
			if err := os.MkdirAll(turnDir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeRecoveryFixture(t, turnDir, TurnManifest{
				SchemaVersion: 1,
				TurnID:        "turn-empty",
				Status:        status,
			}, nil)
			report, err := store.Recover()
			if err != nil {
				t.Fatal(err)
			}
			if report.RetainedTurns != 1 || report.CommittedTurns != 0 || report.RemovedTurns != 0 || len(report.Errors) != 0 {
				t.Fatalf("status=%s: unexpected report %+v", status, report)
			}
			if _, err := os.Stat(journal.path); !os.IsNotExist(err) {
				t.Fatalf("status=%s: journal unexpectedly created", status)
			}
		}
	})
}

func TestResponseComparisonBoundariesMemoryAndGenericExactness(t *testing.T) {
	// base is compact no-meta JSON with no removable outer-brace whitespace,
	// so its direct SHA-256 is the independent authoritative digest.
	base := `{"type":"response.completed","response":{"id":"resp_cmp","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` + strings.Repeat("a", 90*1024) + `"}]}]}}` + "\n"
	baseAuth := sha256.Sum256([]byte(base))

	// Candidate with deep/oversized (>64 KiB, >10k depth) valid metadata matches no-meta transcript.
	deepMeta := `{"ui":{"version":1,"turn_id":"t_big"},"deep":` + nestedDepthJSON(15000) + `,"pad":"` + strings.Repeat("z", 80*1024) + `"}`
	bigCandidate := withTrailingMeta(base, deepMeta)
	shortMetaCandidate := withTrailingMeta(base, `{"ui":{"version":1,"turn_id":"t_s"}}`)

	t.Run("empty-transcript-and-partial-tail-repair", func(t *testing.T) {
		journal, dir := newAppendTestJournal(t)
		candPath := renderedLine(t, dir, "cand.jsonl", strings.TrimSuffix(bigCandidate, "\n"))

		// Empty transcript inserts.
		inserted, err := journal.appendResponseUnlessLast(candPath, baseAuth)
		if err != nil || !inserted {
			t.Fatalf("empty appendResponseUnlessLast = %v, %v", inserted, err)
		}

		// Write a partial trailing line after a shorter neutral-equivalent copy; repair must
		// truncate the partial tail before comparing the last complete line.
		if err := os.WriteFile(journal.path, append([]byte(shortMetaCandidate), []byte(`{"type":"response.completed","broken`)...), 0o600); err != nil {
			t.Fatal(err)
		}
		inserted, err = journal.appendResponseUnlessLast(candPath, baseAuth)
		if err != nil || inserted {
			t.Fatalf("after partial tail repair: inserted=%v err=%v, want false/nil", inserted, err)
		}
		got, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != shortMetaCandidate {
			t.Fatalf("partial tail not repaired or extra append occurred")
		}
	})

	t.Run("last-line-shorter-and-longer-than-candidate", func(t *testing.T) {
		// Transcript tail longer than candidate.
		journal, dir := newAppendTestJournal(t)
		basePath := renderedLine(t, dir, "base.jsonl", strings.TrimSuffix(base, "\n"))
		initial := "\n" + `{"type":"message","role":"user","content":[]}` + "\n" + bigCandidate
		if err := os.WriteFile(journal.path, []byte(initial), 0o600); err != nil {
			t.Fatal(err)
		}
		if inserted, err := journal.appendResponseUnlessLast(basePath, baseAuth); err != nil || inserted {
			t.Fatalf("longer tail vs short candidate: inserted=%v err=%v", inserted, err)
		}

		// Transcript tail shorter than candidate.
		if err := os.WriteFile(journal.path, []byte(base), 0o600); err != nil {
			t.Fatal(err)
		}
		bigPath := renderedLine(t, dir, "big.jsonl", strings.TrimSuffix(bigCandidate, "\n"))
		if inserted, err := journal.appendResponseUnlessLast(bigPath, baseAuth); err != nil || inserted {
			t.Fatalf("short tail vs big candidate: inserted=%v err=%v", inserted, err)
		}
	})

	t.Run("whole-file-search-large-lines-and-escaped-keys", func(t *testing.T) {
		journal, dir := newAppendTestJournal(t)
		escapedMeta := strings.TrimSuffix(base, "}\n") + `,"\u005f_agent_meta":{"deep":` + nestedDepthJSON(15000) + `}}` + "\n"
		nestedLookalike := `{"type":"message","role":"user","payload":` + strings.TrimSuffix(base, "\n") + `}` + "\n"
		content := nestedLookalike +
			`{"type":"message","role":"user","content":[{"type":"input_text","text":"` + strings.Repeat("u", 80*1024) + `"}]}` + "\n" +
			"\n" +
			escapedMeta +
			`{"type":"message","role":"user","content":[]}` + "\n"
		if err := os.WriteFile(journal.path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		basePath := renderedLine(t, dir, "base.jsonl", strings.TrimSuffix(base, "\n"))
		if inserted, err := journal.appendResponseIfAbsent(basePath, baseAuth); err != nil || inserted {
			t.Fatalf("appendResponseIfAbsent missed escaped/deep line: inserted=%v err=%v", inserted, err)
		}
		lookalikeOnly, err := containsResponseNeutralDigest(bytes.NewReader([]byte(nestedLookalike)), int64(len(nestedLookalike)), baseAuth)
		if err != nil || lookalikeOnly {
			t.Fatalf("nested lookalike matched neutral digest: %v, %v", lookalikeOnly, err)
		}
		present, err := journal.containsResponseNeutralHashText(hex.EncodeToString(baseAuth[:]))
		if err != nil || !present {
			t.Fatalf("containsResponseNeutralHashText = %v, %v", present, err)
		}
	})

	t.Run("generic-helpers-remain-strictly-exact", func(t *testing.T) {
		journal, dir := newAppendTestJournal(t)
		smallResp := `{"type":"response.completed","response":{"id":"r_gen","output":[]}}` + "\n"
		smallRespMeta := withTrailingMeta(smallResp, `{"ui":{"version":1,"turn_id":"t_g"}}`)
		if err := os.WriteFile(journal.path, []byte(smallRespMeta), 0o600); err != nil {
			t.Fatal(err)
		}
		p := renderedLine(t, dir, "gen.jsonl", strings.TrimSuffix(smallResp, "\n"))
		if inserted, err := journal.appendFileUnlessLast(p); err != nil || !inserted {
			t.Fatalf("generic appendFileUnlessLast should be exact, got inserted=%v err=%v", inserted, err)
		}
		if ok, err := journal.containsHashText(mustHexSHA256([]byte(smallResp))); err != nil || !ok {
			t.Fatalf("after exact append, containsHashText = %v, %v", ok, err)
		}
		// Before generic append on a meta-only file, containsHashText of no-meta must be false.
		journal2, _ := newAppendTestJournal(t)
		if err := os.WriteFile(journal2.path, []byte(smallRespMeta), 0o600); err != nil {
			t.Fatal(err)
		}
		if ok, err := journal2.containsHashText(mustHexSHA256([]byte(smallResp))); err != nil || ok {
			t.Fatalf("generic containsHashText must stay exact, got ok=%v err=%v", ok, err)
		}
		p2 := renderedLine(t, dir, "gen2.jsonl", strings.TrimSuffix(smallResp, "\n"))
		if inserted, err := journal2.appendFileIfAbsent(p2); err != nil || !inserted {
			t.Fatalf("generic appendFileIfAbsent must stay exact, got inserted=%v err=%v", inserted, err)
		}
	})

	t.Run("reader-io-and-short-read-errors-propagate", func(t *testing.T) {
		smallResp := []byte(`{"type":"response.completed","response":{"id":"r_io","output":[]}}` + "\n")
		target := sha256.Sum256(smallResp)
		injected := errors.New("injected read error")

		errReader := &scriptedReaderAt{data: smallResp, errAtOffset: 0, err: injected, shortAt: -1, eofOnExactAt: -1}
		if _, err := endsWithResponseNeutralDigest(errReader, int64(len(smallResp)), target, nil); !errors.Is(err, injected) {
			t.Fatalf("endsWithResponseNeutralDigest error = %v, want %v", err, injected)
		}
		if _, err := containsResponseNeutralDigest(errReader, int64(len(smallResp)), target); !errors.Is(err, injected) {
			t.Fatalf("containsResponseNeutralDigest error = %v, want %v", err, injected)
		}

		for _, shortErr := range []error{nil, io.EOF} {
			shortReader := &scriptedReaderAt{data: smallResp, shortAt: 0, shortErr: shortErr, eofOnExactAt: -1}
			if _, err := endsWithResponseNeutralDigest(shortReader, int64(len(smallResp)), target, nil); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("endsWithResponseNeutralDigest short (err=%v) = %v, want ErrUnexpectedEOF", shortErr, err)
			}
			if _, err := containsResponseNeutralDigest(shortReader, int64(len(smallResp)), target); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("containsResponseNeutralDigest short (err=%v) = %v, want ErrUnexpectedEOF", shortErr, err)
			}
		}
	})
}

func TestConcurrentCommitAndJournalNeutralChecks(t *testing.T) {
	root := t.TempDir()
	journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)

	const rounds = 8
	var wg sync.WaitGroup
	errs := make(chan error, rounds*3)

	// Worker 1: sequential response turns committing through TurnStore.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for w := 0; w < rounds; w++ {
			turn, err := store.BeginTurn(fmt.Sprintf("turn-conc-%d", w))
			if err != nil {
				errs <- err
				return
			}
			item := fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"w-%d"}]}`, w)
			if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
				_ = turn.Close()
				errs <- err
				return
			}
			if _, err := turn.Commit(completedEvent(fmt.Sprintf("resp_conc_%d", w), item)); err != nil {
				errs <- err
				return
			}
		}
	}()

	// Worker 2: concurrent Journal.Append + neutral hash lookups under j.mu.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for w := 0; w < rounds; w++ {
			if err := journal.Append([]byte(fmt.Sprintf(`{"type":"message","role":"user","content":[{"type":"input_text","text":"u-%d"}]}`, w))); err != nil {
				errs <- err
				return
			}
			if _, err := journal.containsResponseNeutralHashText(strings.Repeat("0", sha256.Size*2)); err != nil {
				errs <- err
				return
			}
		}
	}()

	// Worker 3: concurrent neutral append checks against a shared candidate file.
	candLine := `{"type":"response.completed","response":{"id":"resp_shared","output":[]}}`
	candPath := renderedLine(t, t.TempDir(), "cand.jsonl", candLine)
	candDigest := sha256.Sum256([]byte(candLine + "\n"))
	wg.Add(1)
	go func() {
		defer wg.Done()
		for w := 0; w < rounds; w++ {
			if _, err := journal.appendResponseIfAbsent(candPath, candDigest); err != nil {
				errs <- err
				return
			}
		}
	}()

	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	report, err := store.Recover()
	if err != nil {
		t.Fatal(err)
	}
	if report.InspectedTurns != 0 || len(report.Errors) != 0 {
		t.Fatalf("unexpected recovery report after concurrent commits: %+v", report)
	}
	data, err := os.ReadFile(journal.path)
	if err != nil {
		t.Fatal(err)
	}
	// rounds TurnStore commits + rounds user appends + exactly 1 shared candidate append.
	if bytes.Count(data, []byte("\n")) != rounds*2+1 {
		t.Fatalf("expected %d transcript lines, got %d", rounds*2+1, bytes.Count(data, []byte("\n")))
	}
}
