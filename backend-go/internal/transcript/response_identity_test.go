package transcript

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"testing"
)

func sha256Bytes(data []byte) [sha256.Size]byte {
	return sha256.Sum256(data)
}

func assertDigestMatchesBytes(t *testing.T, record []byte, wantNeutral []byte) [sha256.Size]byte {
	t.Helper()
	got, ok, err := responseNeutralDigest(bytes.NewReader(record), 0, int64(len(record)))
	if err != nil {
		t.Fatalf("unexpected error for %q: %v", snippet(record), err)
	}
	if !ok {
		t.Fatalf("expected ok=true for %q", snippet(record))
	}
	want := sha256Bytes(wantNeutral)
	if got != want {
		t.Fatalf("digest mismatch for %q:\n got %x\nwant %x (neutral=%q)", snippet(record), got, want, snippet(wantNeutral))
	}
	return got
}

func assertUnsupported(t *testing.T, name string, record []byte) {
	t.Helper()
	got, ok, err := responseNeutralDigest(bytes.NewReader(record), 0, int64(len(record)))
	if err != nil {
		t.Fatalf("%s: expected nil err, got %v", name, err)
	}
	if ok {
		t.Fatalf("%s: expected ok=false, got ok=true (digest=%x) for %q", name, got, snippet(record))
	}
	if got != ([sha256.Size]byte{}) {
		t.Fatalf("%s: expected zero digest when ok=false", name)
	}
}

func snippet(b []byte) string {
	if len(b) <= 160 {
		return string(b)
	}
	return string(b[:80]) + "..." + string(b[len(b)-60:])
}

func TestResponseNeutralDigestEquivalence(t *testing.T) {
	base := `{"type":"response.completed","session_turn":2,"session_step":1,"response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}}`
	wantNeutral := []byte(base + "\n")

	oversizedMeta := `{"ui":{"version":1,"turn_id":"t1"},"blob":"` + strings.Repeat("m", 80*1024) + `"}`
	withMeta := base[:len(base)-1] + `,"` + MetaField + `":{"ui":{"version":1,"turn_id":"t1"}}}` + "\n"
	stripped := strings.Replace(withMeta, `,"`+MetaField+`":{"ui":{"version":1,"turn_id":"t1"}}`, strings.Repeat(" ", len(`,"`+MetaField+`":{"ui":{"version":1,"turn_id":"t1"}}`)), 1)

	cases := []struct {
		name   string
		record string
	}{
		{name: "no metadata", record: base + "\n"},
		{name: "ui metadata", record: withMeta},
		{name: "different ui and settings", record: base[:len(base)-1] + `,"` + MetaField + `":{"stored_at":"2026-01-01T00:00:00.000Z","settings":{"version":1,"scope":"requested","mode":"plan"},"ui":{"version":1,"turn_id":"t2"}}}` + "\n"},
		{name: "empty metadata object", record: base[:len(base)-1] + `,"` + MetaField + `":{}}` + "\n"},
		{name: "null metadata", record: base[:len(base)-1] + `,"` + MetaField + `":null}` + "\n"},
		{name: "scalar number metadata", record: base[:len(base)-1] + `,"` + MetaField + `":42}` + "\n"},
		{name: "scalar bool metadata", record: base[:len(base)-1] + `,"` + MetaField + `":false}` + "\n"},
		{name: "scalar string metadata", record: base[:len(base)-1] + `,"` + MetaField + `":"not-an-object"}` + "\n"},
		{name: "array metadata", record: base[:len(base)-1] + `,"` + MetaField + `":[1,"two",{"nested":true}]}` + "\n"},
		{name: "unsupported version metadata", record: base[:len(base)-1] + `,"` + MetaField + `":{"version":999,"ui":{"version":9}}}` + "\n"},
		{name: "oversized valid metadata over 64KiB ceiling", record: base[:len(base)-1] + `,"` + MetaField + `":` + oversizedMeta + `}` + "\n"},
		{name: "strip-local space blanked", record: stripped},
		{name: "spaces and tabs before outer brace without meta", record: base[:len(base)-1] + " \t \r\n }\n"},
		{name: "spaces before comma and around meta", record: base[:len(base)-1] + "  \t , \n \"" + MetaField + "\" : {\"a\":1} \t }\n"},
	}

	wantDigest := assertDigestMatchesBytes(t, wantNeutral, wantNeutral)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := assertDigestMatchesBytes(t, []byte(tc.record), wantNeutral)
			if got != wantDigest {
				t.Fatalf("digest %x != expected %x", got, wantDigest)
			}
		})
	}

	// Leading spaces, after-brace spaces, and CRLF terminators are preserved when metadata is removed.
	for _, tc := range []struct {
		name    string
		with    string
		without string
	}{
		{name: "leading spaces", with: "  " + withMeta, without: "  " + base + "\n"},
		{name: "after-brace spaces", with: strings.TrimSuffix(withMeta, "\n") + " \t\n", without: base + " \t\n"},
		{name: "CRLF terminator", with: strings.TrimSuffix(withMeta, "\n") + "\r\n", without: base + "\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dWith := assertDigestMatchesBytes(t, []byte(tc.with), []byte(tc.without))
			dWithout := assertDigestMatchesBytes(t, []byte(tc.without), []byte(tc.without))
			if dWith != dWithout || dWith == wantDigest {
				t.Fatalf("%s: with=%x without=%x base=%x", tc.name, dWith, dWithout, wantDigest)
			}
		})
	}
}

func TestResponseNeutralDigestSpanOffsetAndKeyOrder(t *testing.T) {
	line1 := `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}` + "\n"
	neutral2 := `{"response":{"id":"resp_order"},"type":"response.completed"}` + "\n"
	line2 := `{"response":{"id":"resp_order"},"type":"response.completed","` + MetaField + `":{"ui":{"version":1,"turn_id":"t"}}}` + "\n"
	line3 := `{"type":"message","role":"user","content":[]}` + "\n"
	transcript := []byte(line1 + line2 + line3)

	start := int64(len(line1))
	end := start + int64(len(line2))
	got, ok, err := responseNeutralDigest(bytes.NewReader(transcript), start, end)
	if err != nil || !ok {
		t.Fatalf("middle span failed: ok=%v err=%v", ok, err)
	}
	if want := sha256Bytes([]byte(neutral2)); got != want {
		t.Fatalf("middle span digest = %x, want %x", got, want)
	}
}

func TestResponseNeutralDigestDifferences(t *testing.T) {
	base := `{"type":"response.completed","session_turn":2,"session_step":1,"response":{"id":"resp_1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}]}}` + "\n"
	baseDigest := assertDigestMatchesBytes(t, []byte(base), []byte(base))

	variants := []struct {
		name   string
		record string
	}{
		{name: "different response id", record: strings.Replace(base, `"resp_1"`, `"resp_2"`, 1)},
		{name: "different output text", record: strings.Replace(base, `"hello"`, `"world"`, 1)},
		{name: "different tool call output", record: strings.Replace(base, `{"type":"output_text","text":"hello"}`, `{"type":"function_call","call_id":"c1","name":"read"}`, 1)},
		{name: "different session_turn", record: strings.Replace(base, `"session_turn":2`, `"session_turn":3`, 1)},
		{name: "different session_step", record: strings.Replace(base, `"session_step":1`, `"session_step":2`, 1)},
		{name: "removed session_step", record: strings.Replace(base, `,"session_step":1`, ``, 1)},
		{name: "added unknown authoritative top-level field", record: base[:len(base)-2] + `,"extra":"__agent_meta:{}"}` + "\n"},
		{name: "other __agent_ field retained", record: base[:len(base)-2] + `,"__agent_other":1}` + "\n"},
		{name: "other __agent_ field changed", record: base[:len(base)-2] + `,"__agent_other":2}` + "\n"},
		{name: "nested __agent_meta inside response", record: strings.Replace(base, `"id":"resp_1"`, `"id":"resp_1","`+MetaField+`":1`, 1)},
		{name: "lookalike string inside response", record: strings.Replace(base, `"hello"`, `"hello\",\"`+MetaField+`\":{\"a\":1}"`, 1)},
		{name: "authoritative internal whitespace difference", record: strings.Replace(base, `"id":"resp_1"`, `"id": "resp_1"`, 1)},
		{name: "authoritative escape byte difference", record: strings.Replace(base, `"hello"`, `"\u0068ello"`, 1)},
		{name: "leading space before outer brace", record: " " + base},
		{name: "space after outer brace", record: strings.TrimSuffix(base, "\n") + " \n"},
		{name: "CRLF line terminator", record: strings.TrimSuffix(base, "\n") + "\r\n"},
		{name: "no line terminator", record: strings.TrimSuffix(base, "\n")},
	}

	seen := map[[sha256.Size]byte]string{baseDigest: "base"}
	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := responseNeutralDigest(bytes.NewReader([]byte(tc.record)), 0, int64(len(tc.record)))
			if err != nil || !ok {
				t.Fatalf("variant %s failed: ok=%v err=%v", tc.name, ok, err)
			}
			if got == baseDigest {
				t.Fatalf("variant %s unexpectedly matched base digest", tc.name)
			}
			if prev, dup := seen[got]; dup {
				t.Fatalf("variant %s collided with %s", tc.name, prev)
			}
			seen[got] = tc.name
		})
	}
}

func TestResponseNeutralDigestEscapedKeysAndValues(t *testing.T) {
	base := `{"type":"response.completed","response":{"id":"r1"}}` + "\n"
	baseDigest := assertDigestMatchesBytes(t, []byte(base), []byte(base))

	// Escaped trailing __agent_meta key is recognized as MetaField and stripped cleanly.
	escapedTrailing := `{"type":"response.completed","response":{"id":"r1"},"\u005f_agent_meta":{"ui":{"version":1}}}` + "\n"
	if got := assertDigestMatchesBytes(t, []byte(escapedTrailing), []byte(base)); got != baseDigest {
		t.Fatalf("escaped trailing __agent_meta digest = %x, want %x", got, baseDigest)
	}

	// Escaped "type" value "response.\u0063ompleted" is recognized, and keeps its original bytes.
	escapedTypeVal := `{"type":"response.\u0063ompleted","response":{"id":"r1"},"__agent_meta":{"x":1}}` + "\n"
	escapedTypeNeutral := `{"type":"response.\u0063ompleted","response":{"id":"r1"}}` + "\n"
	assertDigestMatchesBytes(t, []byte(escapedTypeVal), []byte(escapedTypeNeutral))

	// Escaped unknown authoritative key must never be dropped.
	escapedUnknown1 := `{"type":"response.completed","response":{"id":"r1"},"foo\u0020bar":1,"__agent_meta":{"x":1}}` + "\n"
	escapedUnknown1Neutral := `{"type":"response.completed","response":{"id":"r1"},"foo\u0020bar":1}` + "\n"
	d1 := assertDigestMatchesBytes(t, []byte(escapedUnknown1), []byte(escapedUnknown1Neutral))

	escapedUnknown2 := `{"type":"response.completed","response":{"id":"r1"},"foo\u0020bar":2}` + "\n"
	d2 := assertDigestMatchesBytes(t, []byte(escapedUnknown2), []byte(escapedUnknown2))
	if d1 == baseDigest || d1 == d2 {
		t.Fatalf("escaped unknown authoritative key was dropped or ignored: d1=%x d2=%x base=%x", d1, d2, baseDigest)
	}

	// Double-backslash literal key is not __agent_meta and must be preserved.
	doubleBackslash := `{"type":"response.completed","response":{"id":"r1"},"\\u005f_agent_meta":1}` + "\n"
	if d3 := assertDigestMatchesBytes(t, []byte(doubleBackslash), []byte(doubleBackslash)); d3 == baseDigest {
		t.Fatalf("double-backslash key must not be treated as __agent_meta")
	}

	// Escaped non-trailing or duplicate __agent_meta and escaped duplicate type/response must be unsupported.
	assertUnsupported(t, "escaped non-trailing meta", []byte(`{"type":"response.completed","\u005f_agent_meta":{},"response":{"id":"r1"}}`+"\n"))
	assertUnsupported(t, "escaped duplicate meta", []byte(`{"type":"response.completed","response":{"id":"r1"},"__agent_meta":{},"__agent_\u006deta":{}}`+"\n"))
	assertUnsupported(t, "escaped duplicate type", []byte(`{"type":"response.completed","\u0074ype":"response.completed","response":{"id":"r1"}}`+"\n"))
	assertUnsupported(t, "escaped duplicate response", []byte(`{"type":"response.completed","response":{"id":"r1"},"r\u0065sponse":{"id":"r1"}}`+"\n"))
}

func TestResponseNeutralDigestUnsupportedShapes(t *testing.T) {
	cases := []struct {
		name   string
		record string
	}{
		{name: "empty span", record: ""},
		{name: "empty object", record: "{}"},
		{name: "user message", record: `{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}` + "\n"},
		{name: "response.incomplete", record: `{"type":"response.incomplete","response":{"id":"r1"}}` + "\n"},
		{name: "non-string type", record: `{"type":123,"response":{"id":"r1"}}` + "\n"},
		{name: "missing type", record: `{"response":{"id":"r1"}}` + "\n"},
		{name: "duplicate type", record: `{"type":"message","type":"response.completed","response":{"id":"r1"}}` + "\n"},
		{name: "duplicate type completed", record: `{"type":"response.completed","type":"response.completed","response":{"id":"r1"}}` + "\n"},
		{name: "missing response", record: `{"type":"response.completed"}` + "\n"},
		{name: "response is null", record: `{"type":"response.completed","response":null}` + "\n"},
		{name: "response is array", record: `{"type":"response.completed","response":[]}` + "\n"},
		{name: "response is string", record: `{"type":"response.completed","response":"r1"}` + "\n"},
		{name: "duplicate response", record: `{"type":"response.completed","response":{},"response":{}}` + "\n"},
		{name: "meta not last", record: `{"type":"response.completed","` + MetaField + `":{},"response":{"id":"r1"}}` + "\n"},
		{name: "duplicate meta", record: `{"type":"response.completed","response":{"id":"r1"},"` + MetaField + `":{},"` + MetaField + `":{}}` + "\n"},
		{name: "array outer shape", record: `[{"type":"response.completed","response":{}}]` + "\n"},
		{name: "two records in span", record: `{"type":"response.completed","response":{}}` + "\n" + `{"type":"response.completed","response":{}}` + "\n"},
		{name: "trailing blank line", record: `{"type":"response.completed","response":{}}` + "\n\n"},
		{name: "leading newline", record: "\n" + `{"type":"response.completed","response":{}}` + "\n"},
		{name: "leading junk", record: `x{"type":"response.completed","response":{}}` + "\n"},
		{name: "trailing junk after brace", record: `{"type":"response.completed","response":{}}x` + "\n"},
		{name: "lone CR terminator", record: `{"type":"response.completed","response":{}}` + "\r"},
		{name: "trailing comma", record: `{"type":"response.completed","response":{},}` + "\n"},
		{name: "truncated outer", record: `{"type":"response.completed","response":{}`},
		{name: "truncated string", record: `{"type":"response.completed","response":{"id":"unterminated`},
		{name: "truncated escape", record: `{"type":"response.completed","response":{"id":"abc\`},
		{name: "invalid escape", record: `{"type":"response.completed","response":{"id":"abc\x20"}}` + "\n"},
		{name: "invalid unicode escape", record: `{"type":"response.completed","response":{"id":"abc\u123z"}}` + "\n"},
		{name: "unescaped control byte in string", record: "{\"type\":\"response.completed\",\"response\":{\"id\":\"a\nb\"}}\n"},
		{name: "mismatched shallow brackets", record: `{"type":"response.completed","response":{]}}` + "\n"},
		{name: "invalid number leading zero", record: `{"type":"response.completed","response":{},"n":01}` + "\n"},
		{name: "invalid number trailing dot", record: `{"type":"response.completed","response":{},"n":1.}` + "\n"},
		{name: "invalid number bad exponent", record: `{"type":"response.completed","response":{},"n":1e+}` + "\n"},
		{name: "invalid literal", record: `{"type":"response.completed","response":{},"b":tru}` + "\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertUnsupported(t, tc.name, []byte(tc.record))
		})
	}
}

func TestResponseNeutralDigestBoundariesAndDeepNesting(t *testing.T) {
	// Long unknown top-level key, long authoritative string with escapes/quotes/braces,
	// and large nested lookalike metadata spanning many buffers.
	longUnknownKey := strings.Repeat("k", 70*1024)
	longAuthVal := strings.Repeat(`a\"b\\c\u0064{},"__agent_meta":{},`, 3000)
	base := `{"type":"response.completed","` + longUnknownKey + `":123,"response":{"id":"resp_buf","text":"` + longAuthVal + `","nested":{"__agent_meta":{"fake":true},"arr":[1,2,3]}}}` + "\n"
	deepOpen := strings.Repeat(`{"n":[`, 7500) // 15,000 nesting depth (> maxJSONNestingDepth 10,000)
	deepClose := strings.Repeat(`]}`, 7500)
	deepMeta := deepOpen + `"__agent_meta\":{\"x\":1}"` + deepClose
	withDeepMeta := base[:len(base)-2] + `,"` + MetaField + `":` + deepMeta + `}` + "\n"

	want := sha256Bytes([]byte(base))
	assertDigestMatchesBytes(t, []byte(withDeepMeta), []byte(base))

	// Missing one closing bracket in deep metadata must fail closed.
	brokenDeep := withDeepMeta[:len(withDeepMeta)-3] + "\n"
	assertUnsupported(t, "unclosed deep container", []byte(brokenDeep))

	// Exercise small buffer sizes so escapes, keys, commas, and outer braces cross chunk edges.
	edgeRecord := `{"type":"response.\u0063ompleted","session_turn":12345,"response":{"id":"r","s":"x\"\\\/\u0041{}"},"\u005f_agent_meta":{"k":[1,true,false,null,-1.25e+2]}}` + "\r\n"
	edgeNeutral := `{"type":"response.\u0063ompleted","session_turn":12345,"response":{"id":"r","s":"x\"\\\/\u0041{}"}}` + "\r\n"
	edgeWant := sha256Bytes([]byte(edgeNeutral))
	for _, bufSize := range []int{1, 2, 3, 5, 7, 13, 64, 4096} {
		scanner := &responseIdentityScanner{buf: make([]byte, bufSize), hash: sha256.New()}
		got, ok, err := scanner.digest(bytes.NewReader([]byte(edgeRecord)), 0, int64(len(edgeRecord)))
		if err != nil || !ok || got != edgeWant {
			t.Fatalf("bufSize=%d: got=(%x, ok=%v, err=%v), want=%x", bufSize, got, ok, err, edgeWant)
		}
		// Reusing the same scanner on a second multi-buffer record must reset state cleanly.
		got2, ok2, err2 := scanner.digest(bytes.NewReader([]byte(withDeepMeta)), 0, int64(len(withDeepMeta)))
		if err2 != nil || !ok2 || got2 != want {
			t.Fatalf("bufSize=%d reuse: got=(%x, ok=%v, err=%v), want=%x", bufSize, got2, ok2, err2, want)
		}
	}
}

type scriptedReaderAt struct {
	data         []byte
	errAtOffset  int64
	err          error
	shortAt      int64
	shortErr     error
	eofOnExactAt int64
}

func (s *scriptedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if s.err != nil && off >= s.errAtOffset {
		return 0, s.err
	}
	if off >= int64(len(s.data)) {
		return 0, io.EOF
	}
	avail := copy(p, s.data[off:])
	if s.shortAt >= 0 && off >= s.shortAt && avail > 1 {
		return avail - 1, s.shortErr
	}
	if avail < len(p) {
		return avail, io.EOF
	}
	if s.eofOnExactAt >= 0 && off+int64(avail) >= s.eofOnExactAt {
		return avail, io.EOF
	}
	return avail, nil
}

func TestResponseNeutralDigestErrorsAndShortReads(t *testing.T) {
	valid := []byte(`{"type":"response.completed","response":{"id":"r1","text":"` + strings.Repeat("x", 40*1024) + `"},"` + MetaField + `":{"a":1}}` + "\n")
	wantNeutral := []byte(`{"type":"response.completed","response":{"id":"r1","text":"` + strings.Repeat("x", 40*1024) + `"}}` + "\n")
	want := sha256Bytes(wantNeutral)

	// Invalid inputs / bounds.
	if _, _, err := responseNeutralDigest(nil, 0, 1); err == nil {
		t.Fatal("expected error for nil source")
	}
	if _, _, err := responseNeutralDigest(bytes.NewReader(valid), -1, 1); err == nil {
		t.Fatal("expected error for negative start")
	}
	if _, _, err := responseNeutralDigest(bytes.NewReader(valid), 5, 4); err == nil {
		t.Fatal("expected error for end < start")
	}

	// ReadAt returning n == len(p) and err == io.EOF at exact end must succeed.
	eofExact := &scriptedReaderAt{data: valid, shortAt: -1, eofOnExactAt: int64(len(valid))}
	got, ok, err := responseNeutralDigest(eofExact, 0, int64(len(valid)))
	if err != nil || !ok || got != want {
		t.Fatalf("exact EOF readAt failed: got=%x ok=%v err=%v", got, ok, err)
	}

	// Injected I/O error during Pass 1.
	injected := errors.New("disk read failed")
	pass1Err := &scriptedReaderAt{data: valid, errAtOffset: 32 * 1024, err: injected, shortAt: -1, eofOnExactAt: -1}
	if _, ok, err := responseNeutralDigest(pass1Err, 0, int64(len(valid))); !errors.Is(err, injected) || ok {
		t.Fatalf("expected injected Pass 1 error, got ok=%v err=%v", ok, err)
	}

	// Injected short read with nil error or io.EOF.
	for _, shortErr := range []error{nil, io.EOF} {
		shortReader := &scriptedReaderAt{data: valid, shortAt: 0, shortErr: shortErr, eofOnExactAt: -1}
		if _, ok, err := responseNeutralDigest(shortReader, 0, int64(len(valid))); !errors.Is(err, io.ErrUnexpectedEOF) || ok {
			t.Fatalf("short read (err=%v): expected ErrUnexpectedEOF, got ok=%v err=%v", shortErr, ok, err)
		}
	}

	// Span longer than underlying source triggers io.ErrUnexpectedEOF.
	if _, ok, err := responseNeutralDigest(bytes.NewReader(valid[:100]), 0, int64(len(valid))); !errors.Is(err, io.ErrUnexpectedEOF) || ok {
		t.Fatalf("truncated backing source: expected ErrUnexpectedEOF, got ok=%v err=%v", ok, err)
	}

	// Injected I/O error only on Pass 2 (hash pass after Pass 1 succeeded).
	pass2Err := &pass2FailReaderAt{data: valid, failAfterCalls: 2, err: injected}
	if _, ok, err := responseNeutralDigest(pass2Err, 0, int64(len(valid))); !errors.Is(err, injected) || ok {
		t.Fatalf("expected injected Pass 2 error, got ok=%v err=%v", ok, err)
	}
}

type pass2FailReaderAt struct {
	data           []byte
	calls          int
	failAfterCalls int
	err            error
}

func (p *pass2FailReaderAt) ReadAt(dst []byte, off int64) (int, error) {
	p.calls++
	if p.calls > p.failAfterCalls {
		return 0, p.err
	}
	if off >= int64(len(p.data)) {
		return 0, io.EOF
	}
	n := copy(dst, p.data[off:])
	if n < len(dst) {
		return n, io.EOF
	}
	return n, nil
}
