package transcript

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
)

// ReadCompleteRecordsFile visits the LF-terminated records of the transcript file at path in
// [start,end), opening it read-only. It takes no journal lock and repairs nothing: no byte at or
// after end is read, so a record still being appended across end, like an incomplete final
// record, ends the read without being visited. It returns the first offset not consumed. The
// error of a failed open is returned as it is, so a missing file is os.ErrNotExist.
func ReadCompleteRecordsFile(path string, start, end int64, visit func(offset int64, line []byte) error) (scannedEnd int64, result error) {
	if visit == nil {
		return start, errors.New("transcript record visitor is required")
	}
	if start < 0 || end < start {
		return start, errors.New("transcript record range is invalid")
	}
	file, err := os.Open(path)
	if err != nil {
		return start, err
	}
	defer func() {
		if closeErr := file.Close(); result == nil && closeErr != nil {
			result = fmt.Errorf("close transcript after read-only reading: %w", closeErr)
		}
	}()
	if start > 0 {
		var previous [1]byte
		if n, readErr := file.ReadAt(previous[:], start-1); readErr != nil || n != 1 || previous[0] != '\n' {
			return start, errors.New("transcript range start is not a record boundary")
		}
	}
	reader := bufio.NewReader(io.NewSectionReader(file, start, end-start))
	offset := start
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) == 0 || line[len(line)-1] != '\n' {
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				return offset, fmt.Errorf("read transcript record: %w", readErr)
			}
			return offset, nil
		}
		recordOffset := offset
		offset += int64(len(line))
		if len(line) > 1 {
			if err := visit(recordOffset, line[:len(line)-1]); err != nil {
				return recordOffset, err
			}
		}
	}
}
