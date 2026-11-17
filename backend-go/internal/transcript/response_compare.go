package transcript

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
)

func responseNeutralDigestFile(path string) ([sha256.Size]byte, bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return [sha256.Size]byte{}, false, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return [sha256.Size]byte{}, false, err
	}
	digest, ok, err := responseNeutralDigest(file, 0, info.Size())
	if closeErr := file.Close(); err == nil && closeErr != nil {
		return [sha256.Size]byte{}, false, closeErr
	}
	return digest, ok, err
}

func (j *Journal) appendResponseUnlessLast(sourcePath string, targetDigest [sha256.Size]byte) (bool, error) {
	return j.appendRenderedLine(sourcePath, duplicateResponseAtEnd, targetDigest)
}

func (j *Journal) appendResponseIfAbsent(sourcePath string, targetDigest [sha256.Size]byte) (bool, error) {
	return j.appendRenderedLine(sourcePath, duplicateResponseAnywhere, targetDigest)
}

func (j *Journal) containsResponseNeutralHashText(hashText string) (bool, error) {
	if j == nil {
		return false, errors.New("transcript journal is not initialized")
	}
	rawHash, err := hex.DecodeString(hashText)
	if err != nil || len(rawHash) != sha256.Size {
		return false, errors.New("invalid authoritative transcript hash")
	}
	var target [sha256.Size]byte
	copy(target[:], rawHash)
	j.mu.Lock()
	defer j.mu.Unlock()
	file, err := os.Open(j.path)
	if err != nil {
		return false, fmt.Errorf("open transcript to verify committed line: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return false, fmt.Errorf("stat transcript to verify committed line: %w", err)
	}
	return containsResponseNeutralDigest(file, info.Size(), target)
}

func endsWithResponseNeutralDigest(transcript io.ReaderAt, size int64, target [sha256.Size]byte, buf []byte) (bool, error) {
	if transcript == nil {
		return false, errors.New("transcript source is nil")
	}
	if size <= 0 {
		return false, nil
	}
	var last [1]byte
	n, err := transcript.ReadAt(last[:], size-1)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if n != 1 {
		return false, io.ErrUnexpectedEOF
	}
	if last[0] != '\n' {
		return false, nil
	}
	if len(buf) == 0 {
		buf = make([]byte, responseIdentityBufferBytes)
	}
	var lineStart int64
	cursor := size - 1
	for cursor > 0 {
		chunkSize := int64(len(buf))
		if cursor < chunkSize {
			chunkSize = cursor
		}
		start := cursor - chunkSize
		n, readErr := transcript.ReadAt(buf[:int(chunkSize)], start)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return false, readErr
		}
		if n != int(chunkSize) {
			return false, io.ErrUnexpectedEOF
		}
		if nl := bytes.LastIndexByte(buf[:n], '\n'); nl >= 0 {
			lineStart = start + int64(nl) + 1
			break
		}
		cursor = start
	}
	got, ok, err := responseNeutralDigest(transcript, lineStart, size)
	if err != nil || !ok {
		return false, err
	}
	return got == target, nil
}

func containsResponseNeutralDigest(file io.ReaderAt, size int64, target [sha256.Size]byte) (bool, error) {
	if file == nil {
		return false, errors.New("transcript source is nil")
	}
	if size <= 0 {
		return false, nil
	}
	var scanBuf [responseIdentityBufferBytes]byte
	scanner := newResponseIdentityScanner()
	var lineStart int64
	for offset := int64(0); offset < size; {
		remaining := size - offset
		count := len(scanBuf)
		if remaining < int64(count) {
			count = int(remaining)
		}
		n, readErr := file.ReadAt(scanBuf[:count], offset)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return false, readErr
		}
		if n < count {
			return false, io.ErrUnexpectedEOF
		}
		chunk := scanBuf[:n]
		pos := 0
		for pos < len(chunk) {
			nl := bytes.IndexByte(chunk[pos:], '\n')
			if nl < 0 {
				break
			}
			lineEnd := offset + int64(pos+nl+1)
			got, ok, err := scanner.digest(file, lineStart, lineEnd)
			if err != nil {
				return false, err
			}
			if ok && got == target {
				return true, nil
			}
			lineStart = lineEnd
			pos += nl + 1
		}
		offset += int64(n)
	}
	return false, nil
}
