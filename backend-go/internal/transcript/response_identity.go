package transcript

import (
	"crypto/sha256"
	"errors"
	"hash"
	"io"
	"math"
)

const responseIdentityBufferBytes = 32 * 1024

// responseNeutralDigest returns the SHA-256 digest of the metadata-neutral bytes of one
// supported response.completed record in source[start:end).
//
// Neutral bytes remove at most one trailing top-level MetaField ("__agent_meta") member
// along with its preceding comma, plus any JSON whitespace immediately before the outer
// closing brace (including spaces written by in-place local stripping). Every other byte
// and the line terminator are preserved verbatim.
//
// Preconditions and status:
//   - ok == true, err == nil: source[start:end) is a single JSON object record with one
//     "type" member equal to "response.completed", one "response" object member, valid
//     top-level JSON syntax, valid string escapes and balanced lexical nesting, and at most
//     one MetaField placed last. Nested container values are lexically boundary-scanned
//     (valid strings/escapes, balanced container depth, exact bracket matching through 64
//     nested levels) rather than fully parsed into a tree or validated per nested token.
//   - ok == false, err == nil: source[start:end) is outside that supported contract (for
//     example a non-response record, incomplete/torn syntax, duplicate discriminators,
//     non-trailing/duplicate MetaField, or trailing bytes after the record).
//   - err != nil: invalid [start, end) range, nil source, or an I/O / short-read failure.
func responseNeutralDigest(source io.ReaderAt, start, end int64) ([sha256.Size]byte, bool, error) {
	scanner := newResponseIdentityScanner()
	return scanner.digest(source, start, end)
}

// responseIdentityScanner reuses a fixed-size read buffer and SHA-256 state across calls
// so callers scanning many transcript lines avoid per-line heap allocations.
type responseIdentityScanner struct {
	buf  []byte
	hash hash.Hash
	sum  [sha256.Size]byte
}

func newResponseIdentityScanner() *responseIdentityScanner {
	return &responseIdentityScanner{
		buf:  make([]byte, responseIdentityBufferBytes),
		hash: sha256.New(),
	}
}

func (s *responseIdentityScanner) digest(source io.ReaderAt, start, end int64) ([sha256.Size]byte, bool, error) {
	var zero [sha256.Size]byte
	if source == nil {
		return zero, false, errors.New("transcript source is nil")
	}
	if start < 0 || end < start {
		return zero, false, errors.New("transcript hash range is invalid")
	}
	if start == end {
		return zero, false, nil
	}
	if len(s.buf) == 0 {
		s.buf = make([]byte, responseIdentityBufferBytes)
	}
	if s.hash == nil {
		s.hash = sha256.New()
	}

	reader := spanReader{
		source: source,
		start:  start,
		end:    end,
		buf:    s.buf,
		offset: start,
	}
	prefixEnd, closeBrace, ok, err := scanResponseRecord(&reader)
	if err != nil || !ok {
		return zero, false, err
	}

	s.hash.Reset()
	// Fast path: when the whole span was buffered in one read, hash directly from s.buf.
	if reader.pos == start && int64(reader.n) == end-start {
		_, _ = s.hash.Write(s.buf[:int(prefixEnd-start)])
		_, _ = s.hash.Write(s.buf[int(closeBrace-start):reader.n])
		s.hash.Sum(s.sum[:0])
		return s.sum, true, nil
	}

	if err := hashSpanRange(source, start, prefixEnd, s.buf, s.hash); err != nil {
		return zero, false, err
	}
	if err := hashSpanRange(source, closeBrace, end, s.buf, s.hash); err != nil {
		return zero, false, err
	}
	s.hash.Sum(s.sum[:0])
	return s.sum, true, nil
}

func hashSpanRange(source io.ReaderAt, start, end int64, buf []byte, target hash.Hash) error {
	for offset := start; offset < end; {
		remaining := end - offset
		count := len(buf)
		if remaining < int64(count) {
			count = int(remaining)
		}
		n, err := source.ReadAt(buf[:count], offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if n < count {
			return io.ErrUnexpectedEOF
		}
		if n > count {
			return errors.New("reader returned more bytes than requested")
		}
		_, _ = target.Write(buf[:n])
		offset += int64(n)
	}
	return nil
}

type spanReader struct {
	source io.ReaderAt
	start  int64
	end    int64
	buf    []byte
	pos    int64
	n      int
	idx    int
	offset int64
}

func (r *spanReader) refill() (bool, error) {
	if r.offset >= r.end {
		return false, nil
	}
	remaining := r.end - r.offset
	count := len(r.buf)
	if remaining < int64(count) {
		count = int(remaining)
	}
	n, err := r.source.ReadAt(r.buf[:count], r.offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	if n < count {
		return false, io.ErrUnexpectedEOF
	}
	if n > count {
		return false, errors.New("reader returned more bytes than requested")
	}
	r.pos = r.offset
	r.n = n
	r.idx = 0
	return true, nil
}

func (r *spanReader) peek() (byte, bool, error) {
	if r.idx < r.n {
		return r.buf[r.idx], true, nil
	}
	more, err := r.refill()
	if err != nil || !more {
		return 0, false, err
	}
	return r.buf[r.idx], true, nil
}

func (r *spanReader) advance() {
	r.idx++
	r.offset++
}

func (r *spanReader) next() (byte, bool, error) {
	b, ok, err := r.peek()
	if err != nil || !ok {
		return 0, false, err
	}
	r.idx++
	r.offset++
	return b, true, nil
}

func (r *spanReader) skipHorizontalSpace() error {
	for {
		for r.idx < r.n {
			b := r.buf[r.idx]
			if b != ' ' && b != '\t' {
				return nil
			}
			r.idx++
			r.offset++
		}
		more, err := r.refill()
		if err != nil || !more {
			return err
		}
	}
}

func (r *spanReader) skipJSONWhitespace() error {
	for {
		for r.idx < r.n {
			switch r.buf[r.idx] {
			case ' ', '\t', '\r', '\n':
				r.idx++
				r.offset++
			default:
				return nil
			}
		}
		more, err := r.refill()
		if err != nil || !more {
			return err
		}
	}
}

type topKeyKind uint8

const (
	topKeyOther topKeyKind = iota
	topKeyType
	topKeyResponse
	topKeyMeta
)

func scanResponseRecord(r *spanReader) (prefixEnd int64, closeBrace int64, ok bool, err error) {
	if err := r.skipHorizontalSpace(); err != nil {
		return 0, 0, false, err
	}
	b, hasByte, err := r.peek()
	if err != nil || !hasByte || b != '{' {
		return 0, 0, false, err
	}
	r.advance()

	var (
		memberCount     int64
		typeCount       int64
		typeIsCompleted bool
		responseCount   int64
		metaCount       int64
		lastIsMeta      bool
		prevValueEnd    int64 = -1
		lastValueEnd    int64 = -1
	)

	for {
		if err := r.skipJSONWhitespace(); err != nil {
			return 0, 0, false, err
		}
		b, hasByte, err := r.peek()
		if err != nil || !hasByte {
			return 0, 0, false, err
		}
		if memberCount == 0 && b == '}' {
			return 0, 0, false, nil
		}
		if memberCount > 0 {
			if b == '}' {
				closeBrace = r.offset
				r.advance()
				break
			}
			if b != ',' {
				return 0, 0, false, nil
			}
			r.advance()
			if err := r.skipJSONWhitespace(); err != nil {
				return 0, 0, false, err
			}
			b, hasByte, err = r.peek()
			if err != nil || !hasByte {
				return 0, 0, false, err
			}
		}
		if b != '"' {
			return 0, 0, false, nil
		}

		kind, valid, err := scanTopKey(r)
		if err != nil || !valid {
			return 0, 0, false, err
		}

		if err := r.skipJSONWhitespace(); err != nil {
			return 0, 0, false, err
		}
		b, hasByte, err = r.peek()
		if err != nil || !hasByte || b != ':' {
			return 0, 0, false, err
		}
		r.advance()

		if err := r.skipJSONWhitespace(); err != nil {
			return 0, 0, false, err
		}
		b, hasByte, err = r.peek()
		if err != nil || !hasByte {
			return 0, 0, false, err
		}

		switch kind {
		case topKeyType:
			typeCount++
			if typeCount > 1 || b != '"' {
				return 0, 0, false, nil
			}
			var buf [24]byte
			n, tooLong, nonASCII, validStr, err := scanJSONStringInto(r, buf[:])
			if err != nil || !validStr {
				return 0, 0, false, err
			}
			if tooLong || nonASCII || string(buf[:n]) != "response.completed" {
				return 0, 0, false, nil
			}
			typeIsCompleted = true
		case topKeyResponse:
			responseCount++
			if responseCount > 1 || b != '{' {
				return 0, 0, false, nil
			}
			validContainer, err := scanNestedContainer(r)
			if err != nil || !validContainer {
				return 0, 0, false, err
			}
		case topKeyMeta:
			metaCount++
			if metaCount > 1 {
				return 0, 0, false, nil
			}
			validVal, err := scanTopLevelValue(r)
			if err != nil || !validVal {
				return 0, 0, false, err
			}
		default:
			validVal, err := scanTopLevelValue(r)
			if err != nil || !validVal {
				return 0, 0, false, err
			}
		}

		prevValueEnd = lastValueEnd
		lastValueEnd = r.offset
		lastIsMeta = kind == topKeyMeta
		memberCount++
	}

	if !typeIsCompleted || typeCount != 1 || responseCount != 1 {
		return 0, 0, false, nil
	}
	if metaCount > 0 && !lastIsMeta {
		return 0, 0, false, nil
	}

	if err := r.skipHorizontalSpace(); err != nil {
		return 0, 0, false, err
	}
	b, hasByte, err = r.peek()
	if err != nil {
		return 0, 0, false, err
	}
	if hasByte {
		switch b {
		case '\r':
			r.advance()
			nextByte, hasLF, err := r.peek()
			if err != nil || !hasLF || nextByte != '\n' {
				return 0, 0, false, err
			}
			r.advance()
		case '\n':
			r.advance()
		default:
			return 0, 0, false, nil
		}
		if r.offset != r.end {
			return 0, 0, false, nil
		}
	}

	if lastIsMeta {
		prefixEnd = prevValueEnd
	} else {
		prefixEnd = lastValueEnd
	}
	if prefixEnd <= r.start || prefixEnd > closeBrace || closeBrace >= r.end {
		return 0, 0, false, nil
	}
	return prefixEnd, closeBrace, true, nil
}

func scanTopKey(r *spanReader) (topKeyKind, bool, error) {
	var buf [16]byte
	n, tooLong, nonASCII, valid, err := scanJSONStringInto(r, buf[:])
	if err != nil || !valid {
		return topKeyOther, false, err
	}
	if tooLong || nonASCII {
		return topKeyOther, true, nil
	}
	switch string(buf[:n]) {
	case "type":
		return topKeyType, true, nil
	case "response":
		return topKeyResponse, true, nil
	case MetaField:
		return topKeyMeta, true, nil
	default:
		return topKeyOther, true, nil
	}
}

func scanTopLevelValue(r *spanReader) (bool, error) {
	b, hasByte, err := r.peek()
	if err != nil || !hasByte {
		return false, err
	}
	switch b {
	case '{', '[':
		return scanNestedContainer(r)
	case '"':
		_, _, _, valid, err := scanJSONStringInto(r, nil)
		return valid, err
	case 't':
		return scanLiteral(r, "true")
	case 'f':
		return scanLiteral(r, "false")
	case 'n':
		return scanLiteral(r, "null")
	default:
		if b == '-' || isDigit(b) {
			return scanNumber(r)
		}
		return false, nil
	}
}

func scanNestedContainer(r *spanReader) (bool, error) {
	b, hasByte, err := r.next()
	if err != nil || !hasByte {
		return false, err
	}
	var brackets uint64
	switch b {
	case '{':
	case '[':
		brackets = 1
	default:
		return false, nil
	}
	var depth int64 = 1

	for depth > 0 {
		for r.idx < r.n {
			cur := r.buf[r.idx]
			switch cur {
			case '"':
				_, _, _, valid, err := scanJSONStringInto(r, nil)
				if err != nil || !valid {
					return false, err
				}
			case '{':
				if depth == math.MaxInt64 {
					return false, nil
				}
				if depth < 64 {
					brackets &^= 1 << uint(depth)
				}
				depth++
				r.idx++
				r.offset++
			case '[':
				if depth == math.MaxInt64 {
					return false, nil
				}
				if depth < 64 {
					brackets |= 1 << uint(depth)
				}
				depth++
				r.idx++
				r.offset++
			case '}':
				depth--
				if depth < 64 && (brackets>>uint(depth))&1 != 0 {
					return false, nil
				}
				r.idx++
				r.offset++
				if depth == 0 {
					return true, nil
				}
			case ']':
				depth--
				if depth < 64 && (brackets>>uint(depth))&1 != 1 {
					return false, nil
				}
				r.idx++
				r.offset++
				if depth == 0 {
					return true, nil
				}
			default:
				if cur < 0x20 && cur != '\t' && cur != '\r' && cur != '\n' {
					return false, nil
				}
				r.idx++
				r.offset++
			}
		}
		more, err := r.refill()
		if err != nil {
			return false, err
		}
		if !more {
			return false, nil
		}
	}
	return true, nil
}

// scanJSONStringInto scans one JSON string starting at the opening quote, validating escapes
// and control bytes. When dst is non-empty, it decodes ASCII characters up to len(dst) bytes
// so bounded callers can match known strings (including escaped spellings) in fixed memory.
func scanJSONStringInto(r *spanReader, dst []byte) (decodedLen int, tooLong bool, nonASCII bool, valid bool, err error) {
	openQuote, hasByte, err := r.next()
	if err != nil || !hasByte || openQuote != '"' {
		return 0, false, false, false, err
	}
	capture := len(dst) > 0

	for {
		if capture && !tooLong && !nonASCII {
			for r.idx < r.n {
				b := r.buf[r.idx]
				if b == '"' {
					r.idx++
					r.offset++
					return decodedLen, tooLong, nonASCII, true, nil
				}
				if b == '\\' {
					break
				}
				if b < 0x20 {
					return 0, false, false, false, nil
				}
				r.idx++
				r.offset++
				if b >= 0x80 {
					nonASCII = true
					break
				}
				if decodedLen < len(dst) {
					dst[decodedLen] = b
					decodedLen++
				} else {
					tooLong = true
					break
				}
			}
		} else {
			for r.idx < r.n {
				b := r.buf[r.idx]
				if b == '"' {
					r.idx++
					r.offset++
					return decodedLen, tooLong, nonASCII, true, nil
				}
				if b == '\\' {
					break
				}
				if b < 0x20 {
					return 0, false, false, false, nil
				}
				r.idx++
				r.offset++
			}
		}

		if r.idx >= r.n {
			more, err := r.refill()
			if err != nil {
				return 0, false, false, false, err
			}
			if !more {
				return 0, false, false, false, nil
			}
			continue
		}
		if r.buf[r.idx] != '\\' {
			continue
		}

		// Current byte is '\\'.
		r.idx++
		r.offset++
		esc, hasEsc, err := r.next()
		if err != nil || !hasEsc {
			return 0, false, false, false, err
		}
		var decoded byte
		var decodedIsASCII bool
		switch esc {
		case '"', '\\', '/':
			decoded, decodedIsASCII = esc, true
		case 'b':
			decoded, decodedIsASCII = '\b', true
		case 'f':
			decoded, decodedIsASCII = '\f', true
		case 'n':
			decoded, decodedIsASCII = '\n', true
		case 'r':
			decoded, decodedIsASCII = '\r', true
		case 't':
			decoded, decodedIsASCII = '\t', true
		case 'u':
			var code uint32
			for range 4 {
				digit, hasDigit, err := r.next()
				if err != nil || !hasDigit || !isHexDigit(digit) {
					return 0, false, false, false, err
				}
				code = (code << 4) | uint32(hexDigitValue(digit))
			}
			if code < 0x80 {
				decoded, decodedIsASCII = byte(code), true
			} else if capture {
				nonASCII = true
			}
		default:
			return 0, false, false, false, nil
		}

		if capture && !tooLong && !nonASCII && decodedIsASCII {
			if decodedLen < len(dst) {
				dst[decodedLen] = decoded
				decodedLen++
			} else {
				tooLong = true
			}
		}
	}
}

func hexDigitValue(b byte) byte {
	switch {
	case b >= '0' && b <= '9':
		return b - '0'
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10
	default:
		return b - 'A' + 10
	}
}

func scanLiteral(r *spanReader, literal string) (bool, error) {
	for i := 0; i < len(literal); i++ {
		b, hasByte, err := r.next()
		if err != nil || !hasByte || b != literal[i] {
			return false, err
		}
	}
	return true, nil
}

func scanNumber(r *spanReader) (bool, error) {
	b, hasByte, err := r.peek()
	if err != nil || !hasByte {
		return false, err
	}
	if b == '-' {
		r.advance()
		b, hasByte, err = r.peek()
		if err != nil || !hasByte {
			return false, err
		}
	}
	if !isDigit(b) {
		return false, nil
	}
	if b == '0' {
		r.advance()
	} else {
		for {
			r.advance()
			b, hasByte, err = r.peek()
			if err != nil {
				return false, err
			}
			if !hasByte || !isDigit(b) {
				break
			}
		}
	}

	b, hasByte, err = r.peek()
	if err != nil {
		return false, err
	}
	if hasByte && b == '.' {
		r.advance()
		b, hasByte, err = r.peek()
		if err != nil || !hasByte || !isDigit(b) {
			return false, err
		}
		for {
			r.advance()
			b, hasByte, err = r.peek()
			if err != nil {
				return false, err
			}
			if !hasByte || !isDigit(b) {
				break
			}
		}
	}

	b, hasByte, err = r.peek()
	if err != nil {
		return false, err
	}
	if hasByte && (b == 'e' || b == 'E') {
		r.advance()
		b, hasByte, err = r.peek()
		if err != nil || !hasByte {
			return false, err
		}
		if b == '+' || b == '-' {
			r.advance()
			b, hasByte, err = r.peek()
			if err != nil || !hasByte {
				return false, err
			}
		}
		if !isDigit(b) {
			return false, nil
		}
		for {
			r.advance()
			b, hasByte, err = r.peek()
			if err != nil {
				return false, err
			}
			if !hasByte || !isDigit(b) {
				break
			}
		}
	}
	return true, nil
}
