package transcript

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCommitWithOptionsProducesOnlyResponseUI(t *testing.T) {
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}`

	for _, mode := range []ResponseMetadataMode{ResponseMetadataMinimal, ResponseMetadataFull} {
		t.Run(string(mode), func(t *testing.T) {
			// Include a spoofed top-level __agent_meta on the event and a nested __agent_meta inside response.
			// Top-level spoofed __agent_meta is ignored by makeCompletionPlan; nested __agent_meta inside
			// response is dropped in minimal mode and preserved inside response in full mode.
			completed := []byte(`{"type":"response.completed","session_turn":1,"session_step":2,"__agent_meta":{"ui":{"version":1,"turn_id":"spoof","kind":"steer"},"stored_at":"2026-01-01T00:00:00.000Z"},"response":{"id":"resp_ui","status":"completed","__agent_meta":{"nested":1},"extra_field":"kept_only_in_full","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}`)

			var wantNoMeta string
			if mode == ResponseMetadataMinimal {
				wantNoMeta = `{"type":"response.completed","session_turn":1,"session_step":2,"response":{"id":"resp_ui","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}` + "\n"
			} else {
				wantNoMeta = `{"type":"response.completed","session_turn":1,"session_step":2,"response":{"id":"resp_ui","status":"completed","__agent_meta":{"nested":1},"extra_field":"kept_only_in_full","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}}` + "\n"
			}

			runCommit := func(t *testing.T, legacyUserTimestamp bool, useOptions bool, opts ResponseCommitOptions) (string, CommitResult) {
				t.Helper()
				root := t.TempDir()
				journal, err := NewJournal(filepath.Join(root, "messages.jsonl"), DurabilityProcess)
				if err != nil {
					t.Fatal(err)
				}
				store, err := NewTurnStore(journal, filepath.Join(root, "staging"), TurnStoreOptions{
					MaxItemBytes:     1 << 20,
					ResponseMetadata: mode,
					UserTimestamp:    legacyUserTimestamp,
					MetaMaxBytes:     DefaultMetaMaxBytes,
				})
				if err != nil {
					t.Fatal(err)
				}
				turn, err := store.BeginTurn("stage-round-0")
				if err != nil {
					t.Fatal(err)
				}
				if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
					t.Fatal(err)
				}
				var res CommitResult
				if useOptions {
					res, err = turn.CommitWithOptions(completed, opts, nil)
				} else {
					res, err = turn.CommitWithObserver(completed, nil)
				}
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(journal.path)
				if err != nil {
					t.Fatal(err)
				}
				return string(data), res
			}

			// Legacy wrapper on a store with UserTimestamp=true must write exact no-meta bytes.
			legacyGot, legacyRes := runCommit(t, true, false, ResponseCommitOptions{})
			if legacyGot != wantNoMeta {
				t.Fatalf("legacy wrapper got:\n%s\nwant:\n%s", legacyGot, wantNoMeta)
			}
			if legacyRes.Bytes != int64(len(wantNoMeta)) || legacyRes.LineHash != mustHexSHA256([]byte(wantNoMeta)) {
				t.Fatalf("legacy CommitResult = %+v", legacyRes)
			}

			// Explicit options with UIHints=false (even with UserTimestamp and TurnSettings on) must write exact no-meta bytes.
			offGot, _ := runCommit(t, true, true, ResponseCommitOptions{
				Metadata:  MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: false, MaxBytes: DefaultMetaMaxBytes},
				RunTurnID: "turn-ignored",
			})
			if offGot != wantNoMeta {
				t.Fatalf("UIHints=false got:\n%s\nwant:\n%s", offGot, wantNoMeta)
			}

			// Enabled UIHints writes only trailing __agent_meta.ui with version and escaped RunTurnID.
			runID := "turn-\"1\"\\\n<tag>&"
			const wantTurnIDJSON = `"turn-\"1\"\\\n<tag>&"`
			wantTrailing := `,"__agent_meta":{"ui":{"version":1,"turn_id":` + wantTurnIDJSON + `}}}` + "\n"
			wantAnnotated := strings.TrimSuffix(wantNoMeta, "}\n") + wantTrailing

			onGot, onRes := runCommit(t, false, true, ResponseCommitOptions{
				Metadata:  MetadataPreferences{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: DefaultMetaMaxBytes},
				RunTurnID: runID,
			})
			if onGot != wantAnnotated {
				t.Fatalf("UIHints=true got:\n%s\nwant:\n%s", onGot, wantAnnotated)
			}
			if onRes.Bytes != int64(len(wantAnnotated)) || onRes.LineHash != mustHexSHA256([]byte(wantAnnotated)) {
				t.Fatalf("annotated CommitResult = %+v", onRes)
			}
			meta := ReadMeta([]byte(onGot))
			if meta.StoredAt != "" || meta.Settings != nil || meta.UI == nil || *meta.UI != (UIMeta{TurnID: runID}) {
				t.Fatalf("ReadMeta = %+v (UI=%+v)", meta, meta.UI)
			}
			if dropped, err := DropTrailingMeta([]byte(onGot)); err != nil || string(dropped) != wantNoMeta {
				t.Fatalf("DropTrailingMeta = %q, err=%v, want %q", dropped, err, wantNoMeta)
			}
			if mode == ResponseMetadataFull && !strings.Contains(onGot, `"response":{"id":"resp_ui","status":"completed","__agent_meta":{"nested":1}`) {
				t.Fatalf("full mode lost nested authoritative __agent_meta: %s", onGot)
			}
		})
	}

	// Empty output array (0 staged items) also renders valid JSON with trailing UI overlay.
	t.Run("empty-output", func(t *testing.T) {
		root := t.TempDir()
		journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
		turn, err := store.BeginTurn("turn-empty-out")
		if err != nil {
			t.Fatal(err)
		}
		emptyCompleted := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_empty","status":"completed","output":[]}}`)
		want := `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_empty","status":"completed","output":[]},"__agent_meta":{"ui":{"version":1,"turn_id":"run-empty"}}}` + "\n"
		if _, err := turn.CommitWithOptions(emptyCompleted, ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true}, RunTurnID: "run-empty"}, nil); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("empty output got:\n%s\nwant:\n%s", got, want)
		}
	})
}

func TestCommitWithOptionsOmissionBoundsAndMaxItemBytes(t *testing.T) {
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}`
	completed := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_bound","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}]}}`)
	wantNoMeta := `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_bound","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}]}}` + "\n"

	// Prefix/suffix size of {"ui":{"version":1,"turn_id":"..."}} is 33 bytes for ASCII IDs.
	const uiOverhead = len(`{"ui":{"version":1,"turn_id":""}}`)
	cases := []struct {
		name      string
		opts      ResponseCommitOptions
		wantAdded bool
	}{
		{name: "zero options", opts: ResponseCommitOptions{}, wantAdded: false},
		{name: "ui disabled", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UserTimestamp: true, TurnSettings: true, MaxBytes: 4096}, RunTurnID: "t1"}, wantAdded: false},
		{name: "empty run turn id", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: 4096}, RunTurnID: ""}, wantAdded: false},
		{name: "invalid utf8 run turn id", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: 4096}, RunTurnID: "turn-\xff"}, wantAdded: false},
		{name: "cap 1 omits", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: 1}, RunTurnID: "t"}, wantAdded: false},
		{name: "cap 64 exact fit", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: 64}, RunTurnID: strings.Repeat("a", 64-uiOverhead)}, wantAdded: true},
		{name: "cap 64 one over omits", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: 64}, RunTurnID: strings.Repeat("a", 64-uiOverhead+1)}, wantAdded: false},
		{name: "cap 0 defaults to 4096 fit", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: 0}, RunTurnID: strings.Repeat("b", DefaultMetaMaxBytes-uiOverhead)}, wantAdded: true},
		{name: "cap negative defaults to 4096 one over omits", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: -1}, RunTurnID: strings.Repeat("b", DefaultMetaMaxBytes-uiOverhead+1)}, wantAdded: false},
		{name: "cap clamped to 65536 fit", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: MetaEnvelopeMaxBytes + 1000}, RunTurnID: strings.Repeat("c", MetaEnvelopeMaxBytes-uiOverhead)}, wantAdded: true},
		{name: "cap clamped to 65536 one over omits", opts: ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: MetaEnvelopeMaxBytes + 1000}, RunTurnID: strings.Repeat("c", MetaEnvelopeMaxBytes-uiOverhead+1)}, wantAdded: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			journal, store := newTestTurnStore(t, root, DurabilityProcess, ResponseMetadataMinimal)
			turn, err := store.BeginTurn("turn-bound")
			if err != nil {
				t.Fatal(err)
			}
			if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
				t.Fatal(err)
			}
			res, err := turn.CommitWithOptions(completed, tc.opts, nil)
			if err != nil {
				t.Fatalf("CommitWithOptions error = %v", err)
			}
			got, err := os.ReadFile(journal.path)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.wantAdded {
				if string(got) != wantNoMeta {
					t.Fatalf("got %q, want %q", got, wantNoMeta)
				}
				return
			}
			meta := ReadMeta(got)
			if meta.UI == nil || meta.UI.TurnID != tc.opts.RunTurnID || meta.StoredAt != "" || meta.Settings != nil {
				t.Fatalf("meta = %+v", meta)
			}
			dropped, err := DropTrailingMeta(got)
			if err != nil || string(dropped) != wantNoMeta {
				t.Fatalf("DropTrailingMeta = %q, err=%v", dropped, err)
			}
			if res.Bytes != int64(len(got)) || res.LineHash != mustHexSHA256(got) {
				t.Fatalf("CommitResult = %+v, len=%d", res, len(got))
			}
		})
	}

	// An output item right at MaxItemBytes still commits with enabled UI (no annotation-sized line limit).
	t.Run("max item bytes plus ui", func(t *testing.T) {
		root := t.TempDir()
		journal, err := NewJournal(filepath.Join(root, "messages.jsonl"), DurabilityProcess)
		if err != nil {
			t.Fatal(err)
		}
		exactItemPrefix := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"`
		exactItemSuffix := `"}]}`
		maxItemBytes := int64(len(exactItemPrefix) + 512 + len(exactItemSuffix))
		exactItem := exactItemPrefix + strings.Repeat("x", 512) + exactItemSuffix
		store, err := NewTurnStore(journal, filepath.Join(root, "staging"), TurnStoreOptions{
			MaxItemBytes:     maxItemBytes,
			ResponseMetadata: ResponseMetadataMinimal,
		})
		if err != nil {
			t.Fatal(err)
		}
		turn, err := store.BeginTurn("turn-exact-item")
		if err != nil {
			t.Fatal(err)
		}
		if err := turn.StageOutputItem(outputItemEvent(0, exactItem)); err != nil {
			t.Fatalf("StageOutputItem at exact MaxItemBytes failed: %v", err)
		}
		comp := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_exact","status":"completed","output":[` + exactItem + `]}}`)
		opts := ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: DefaultMetaMaxBytes}, RunTurnID: "run-exact-item"}
		if _, err := turn.CommitWithOptions(comp, opts, nil); err != nil {
			t.Fatalf("CommitWithOptions at exact MaxItemBytes failed: %v", err)
		}
		data, err := os.ReadFile(journal.path)
		if err != nil {
			t.Fatal(err)
		}
		if meta := ReadMeta(data); meta.UI == nil || meta.UI.TurnID != "run-exact-item" {
			t.Fatalf("meta = %+v", meta)
		}
	})
}

func TestCommitWithOptionsIdentityDedupeAndRecovery(t *testing.T) {
	item := `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"idempotent"}]}`
	completed := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_idem","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"idempotent"}]}]}}`)
	wantNoMeta := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_idem","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"idempotent"}]}]}}` + "\n")
	wantUI1 := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_idem","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"idempotent"}]}]},"__agent_meta":{"ui":{"version":1,"turn_id":"turn-ui-1"}}}` + "\n")
	wantUI2 := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_idem","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"idempotent"}]}]},"__agent_meta":{"ui":{"version":1,"turn_id":"turn-ui-2"}}}` + "\n")

	wantAuthHex := mustHexSHA256(wantNoMeta)
	wantUI1Hex := mustHexSHA256(wantUI1)
	wantUI2Hex := mustHexSHA256(wantUI2)

	// 1. Pre-append and observer manifests carry independent authoritative and full digests.
	root := t.TempDir()
	journal, store := newTestTurnStore(t, root, DurabilityStrict, ResponseMetadataMinimal)
	turn, err := store.BeginTurn("turn-ui-1-stage")
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(journal.path, 0o755); err != nil {
		t.Fatal(err)
	}
	opts1 := ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: DefaultMetaMaxBytes}, RunTurnID: "turn-ui-1"}
	if _, err := turn.CommitWithOptions(completed, opts1, nil); err == nil {
		t.Fatal("expected append error when messages.jsonl is a directory")
	}
	turnDir := filepath.Join(root, "staging", "turn-ui-1-stage")
	preManifest := readManifestFile(t, filepath.Join(turnDir, manifestFilename))
	finalBytes, err := os.ReadFile(filepath.Join(turnDir, finalFilename))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(finalBytes, wantUI1) {
		t.Fatalf("staged final.jsonl = %q, want %q", finalBytes, wantUI1)
	}
	if preManifest.Status != "committing" || preManifest.AuthoritativeLineSHA256 != wantAuthHex || preManifest.CanonicalLineSHA256 != wantUI1Hex {
		t.Fatalf("pre-append manifest = %+v, want auth=%s full=%s", preManifest, wantAuthHex, wantUI1Hex)
	}
	_ = turn.Close()
	if err := os.Remove(journal.path); err != nil {
		t.Fatal(err)
	}
	// Recover the staged annotated turn onto an empty transcript.
	report, err := store.Recover()
	if err != nil {
		t.Fatal(err)
	}
	if report.CommittedTurns != 1 || report.RemovedTurns != 1 || len(report.Errors) != 0 {
		t.Fatalf("recover onto empty transcript = %+v", report)
	}
	if got, err := os.ReadFile(journal.path); err != nil || !bytes.Equal(got, wantUI1) {
		t.Fatalf("recovered transcript = %q, err=%v", got, err)
	}

	// 2. Observer manifest check on live annotated commit.
	obsRoot := t.TempDir()
	obsJournal, obsStore := newTestTurnStore(t, obsRoot, DurabilityStrict, ResponseMetadataMinimal)
	obsTurn, err := obsStore.BeginTurn("turn-ui-obs")
	if err != nil {
		t.Fatal(err)
	}
	if err := obsTurn.StageOutputItem(outputItemEvent(0, item)); err != nil {
		t.Fatal(err)
	}
	var obsManifest TurnManifest
	obsRes, err := obsTurn.CommitWithOptions(completed, opts1, func(res CommitResult) {
		obsManifest = readManifestFile(t, filepath.Join(obsRoot, "staging", "turn-ui-obs", manifestFilename))
		if res.LineHash != wantUI1Hex || res.Bytes != int64(len(wantUI1)) || res.AlreadyPresent {
			t.Errorf("observer CommitResult = %+v", res)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if obsManifest.Status != "committed" || obsManifest.AuthoritativeLineSHA256 != wantAuthHex || obsManifest.CanonicalLineSHA256 != wantUI1Hex {
		t.Fatalf("observer manifest = %+v", obsManifest)
	}
	if obsRes.LineHash != wantUI1Hex || obsRes.Bytes != int64(len(wantUI1)) {
		t.Fatalf("obsRes = %+v", obsRes)
	}
	_ = obsJournal

	// 3. Live tail dedupe across different UI turn_id, missing metadata, and StripLocalFields.
	stripPath := filepath.Join(t.TempDir(), "strip.jsonl")
	if err := os.WriteFile(stripPath, wantUI1, 0o600); err != nil {
		t.Fatal(err)
	}
	if counts, err := StripLocalFields(stripPath, true, true); err != nil || counts.Meta != 1 {
		t.Fatalf("StripLocalFields counts=%+v err=%v", counts, err)
	}
	strippedUI1, err := os.ReadFile(stripPath)
	if err != nil {
		t.Fatal(err)
	}
	opts2 := ResponseCommitOptions{Metadata: MetadataPreferences{UIHints: true, MaxBytes: DefaultMetaMaxBytes}, RunTurnID: "turn-ui-2"}
	for name, existing := range map[string][]byte{
		"different-ui": wantUI1,
		"no-meta":      wantNoMeta,
		"stripped":     strippedUI1,
	} {
		t.Run("live-dedupe-"+name, func(t *testing.T) {
			r := t.TempDir()
			j, s := newTestTurnStore(t, r, DurabilityProcess, ResponseMetadataMinimal)
			if err := os.WriteFile(j.path, existing, 0o600); err != nil {
				t.Fatal(err)
			}
			turn, err := s.BeginTurn("turn-ui-2-stage")
			if err != nil {
				t.Fatal(err)
			}
			if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
				t.Fatal(err)
			}
			res, err := turn.CommitWithOptions(completed, opts2, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !res.AlreadyPresent || res.LineHash != wantUI2Hex || res.Bytes != int64(len(wantUI2)) {
				t.Fatalf("CommitResult = %+v, want AlreadyPresent=true hash=%s len=%d", res, wantUI2Hex, len(wantUI2))
			}
			got, err := os.ReadFile(j.path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, existing) {
				t.Fatalf("transcript rewritten on dedupe:\n%s\nwant:\n%s", got, existing)
			}
		})
	}

	// 4. Staged recovery & committed cleanup after optional change / StripLocalFields, plus authoritative negative control.
	t.Run("recovery-staged-and-committed", func(t *testing.T) {
		for variantName, transcriptBytes := range map[string][]byte{
			"other-turn-id": wantUI2,
			"stripped":      strippedUI1,
		} {
			// Staged final.jsonl from pre-append annotated turn-ui-1 dedupes against variant transcript.
			r := t.TempDir()
			j, s := newTestTurnStore(t, r, DurabilityProcess, ResponseMetadataMinimal)
			turn, err := s.BeginTurn("turn-ui-1-crash")
			if err != nil {
				t.Fatal(err)
			}
			if err := turn.StageOutputItem(outputItemEvent(0, item)); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(j.path, 0o755); err != nil {
				t.Fatal(err)
			}
			if _, err := turn.CommitWithOptions(completed, opts1, nil); err == nil {
				t.Fatal("expected dir-block error")
			}
			_ = turn.Close()
			if err := os.Remove(j.path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(j.path, transcriptBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			rep, err := s.Recover()
			if err != nil || rep.CommittedTurns != 1 || rep.RemovedTurns != 1 || len(rep.Errors) != 0 {
				t.Fatalf("staged recovery (%s) = %+v, err=%v", variantName, rep, err)
			}
			if got, err := os.ReadFile(j.path); err != nil || !bytes.Equal(got, transcriptBytes) {
				t.Fatalf("staged recovery (%s) modified transcript: %q", variantName, got)
			}

			// Committed / final-absent cleanup removes staging when transcript holds variantBytes.
			r2 := t.TempDir()
			j2, s2 := newTestTurnStore(t, r2, DurabilityProcess, ResponseMetadataMinimal)
			if err := os.WriteFile(j2.path, transcriptBytes, 0o600); err != nil {
				t.Fatal(err)
			}
			committedDir := filepath.Join(r2, "staging", "turn-committed-ui")
			if err := os.MkdirAll(committedDir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeRecoveryFixture(t, committedDir, TurnManifest{
				SchemaVersion:           1,
				TurnID:                  "turn-committed-ui",
				Status:                  "committed",
				CanonicalLineSHA256:     wantUI1Hex,
				AuthoritativeLineSHA256: wantAuthHex,
			}, nil)
			rep2, err := s2.Recover()
			if err != nil || rep2.RemovedTurns != 1 || len(rep2.Errors) != 0 {
				t.Fatalf("committed cleanup (%s) = %+v, err=%v", variantName, rep2, err)
			}
		}

		// Authoritative change negative control: retains staging with error even with matching UI overlay.
		rNeg := t.TempDir()
		jNeg, sNeg := newTestTurnStore(t, rNeg, DurabilityProcess, ResponseMetadataMinimal)
		otherAuth := []byte(`{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_idem","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"TAMPERED"}]}]},"__agent_meta":{"ui":{"version":1,"turn_id":"turn-ui-1"}}}` + "\n")
		if err := os.WriteFile(jNeg.path, otherAuth, 0o600); err != nil {
			t.Fatal(err)
		}
		negDir := filepath.Join(rNeg, "staging", "turn-neg-ui")
		if err := os.MkdirAll(negDir, 0o755); err != nil {
			t.Fatal(err)
		}
		writeRecoveryFixture(t, negDir, TurnManifest{
			SchemaVersion:           1,
			TurnID:                  "turn-neg-ui",
			Status:                  "committed",
			CanonicalLineSHA256:     wantUI1Hex,
			AuthoritativeLineSHA256: wantAuthHex,
		}, nil)
		repNeg, err := sNeg.Recover()
		if err != nil {
			t.Fatal(err)
		}
		if repNeg.RetainedTurns != 1 || repNeg.RemovedTurns != 0 || len(repNeg.Errors) == 0 {
			t.Fatalf("negative control expected retained error, got %+v", repNeg)
		}
	})
}
