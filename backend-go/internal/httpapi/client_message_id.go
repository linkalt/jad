package httpapi

import (
	"bytes"
	"encoding/json"

	"jad/backend-go/internal/transcript"
)

// maxEncodedClientMessageIDBytes is the largest JSON string encoding of a valid client
// message ID: every printable ASCII byte needs at most six bytes (\u00XX) plus quotes.
const maxEncodedClientMessageIDBytes = 2 + 6*transcript.ClientMessageIDMaxBytes

// parseOptionalClientMessageID reads an optional correlation token from a JSON value.
// Missing, non-string, invalid, or oversized values become empty without an error.
// Leading and trailing JSON whitespace outside quotes is ignored without copying; spaces
// inside the decoded string are preserved untouched because space is printable ASCII.
func parseOptionalClientMessageID(raw []byte) string {
	raw = bytes.Trim(raw, " \t\r\n")
	if len(raw) < 3 || raw[0] != '"' || raw[len(raw)-1] != '"' || len(raw) > maxEncodedClientMessageIDBytes {
		return ""
	}
	var token string
	if err := json.Unmarshal(raw, &token); err != nil {
		return ""
	}
	if !transcript.ValidClientMessageID(token) {
		return ""
	}
	return token
}
