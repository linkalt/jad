package transcript

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeNeutralDigestFixture(b *testing.B, authBytes, metaBytes int) (*os.File, int64) {
	b.Helper()
	path := filepath.Join(b.TempDir(), "record.jsonl")
	line := `{"type":"response.completed","session_turn":1,"session_step":1,"response":{"id":"resp_bench","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` +
		strings.Repeat("a", authBytes) +
		`"}]}]},"__agent_meta":{"ui":{"version":1,"turn_id":"turn_1"},"pad":"` +
		strings.Repeat("m", metaBytes) + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		b.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = file.Close() })
	return file, int64(len(line))
}

// BenchmarkResponseNeutralDigest measures fixed-buffer scanning and hashing on a small
// record and a multi-megabyte record backed by a file (os.File as io.ReaderAt), both via
// the standalone helper and via a reused responseIdentityScanner.
func BenchmarkResponseNeutralDigest(b *testing.B) {
	for _, tc := range []struct {
		name      string
		authBytes int
		metaBytes int
	}{
		{name: "small-256B", authBytes: 120, metaBytes: 32},
		{name: "large-2MiB", authBytes: 2 << 20, metaBytes: 128 << 10},
	} {
		b.Run("standalone/"+tc.name, func(b *testing.B) {
			file, size := writeNeutralDigestFixture(b, tc.authBytes, tc.metaBytes)
			b.SetBytes(size)
			b.ReportAllocs()
			b.ResetTimer()
			var sink [sha256.Size]byte
			for i := 0; i < b.N; i++ {
				digest, ok, err := responseNeutralDigest(file, 0, size)
				if err != nil || !ok {
					b.Fatalf("digest failed: ok=%v err=%v", ok, err)
				}
				sink = digest
			}
			_ = sink
		})
		b.Run("reused-scanner/"+tc.name, func(b *testing.B) {
			file, size := writeNeutralDigestFixture(b, tc.authBytes, tc.metaBytes)
			scanner := newResponseIdentityScanner()
			b.SetBytes(size)
			b.ReportAllocs()
			b.ResetTimer()
			var sink [sha256.Size]byte
			for i := 0; i < b.N; i++ {
				digest, ok, err := scanner.digest(file, 0, size)
				if err != nil || !ok {
					b.Fatalf("digest failed: ok=%v err=%v", ok, err)
				}
				sink = digest
			}
			_ = sink
		})
	}
}
