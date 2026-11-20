package openaiapi

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// reservedExtraHeaders are set by the Responses client; extra_headers cannot replace them.
// The list matches the Chat Completions adapter's.
var reservedExtraHeaders = []string{"authorization", "content-type", "content-length", "host", "accept"}

// ValidateExtraHeaders checks the extra request headers of a Config. Names are checked in
// sorted order so the first error is the same on every run.
func ValidateExtraHeaders(headers map[string]string) error {
	seen := make(map[string]string, len(headers))
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		if !validHeaderName(name) {
			return fmt.Errorf("extra_headers: %q is not an HTTP header name", name)
		}
		lower := strings.ToLower(name)
		if slices.Contains(reservedExtraHeaders, lower) {
			return fmt.Errorf("extra_headers: %s is set by the Responses client", name)
		}
		if first, ok := seen[lower]; ok {
			return fmt.Errorf("extra_headers: %s duplicates %s (HTTP header names are case-insensitive)", name, first)
		}
		seen[lower] = name
		if strings.ContainsAny(headers[name], "\r\n") {
			return fmt.Errorf("extra_headers: the value of %s has a line break", name)
		}
	}
	return nil
}

// validHeaderName reports whether name is an RFC 9110 token.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}
	return true
}
