package app

import (
	"encoding/json"
	"regexp"
	"strings"
)

// v2ResultError is the error code in the head (the first line) of a v2 tool result: "" for a
// success, or for text without a v2 head.
func v2ResultError(out string) string {
	first, _, _ := strings.Cut(out, "\n")
	var head struct {
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(first), &head) != nil {
		return ""
	}
	return head.Error
}

// v2ResultBody is the text after the head line of a v2 tool result.
func v2ResultBody(out string) string {
	_, body, _ := strings.Cut(out, "\n")
	return body
}

// asyncSectionHeader matches the header of a handle section of a v2 async wait or status
// result: "== <id> <state>", maybe followed by the reason.
var asyncSectionHeader = regexp.MustCompile(`(?m)^== \S+ (\w+)`)

// hasAsyncState reports whether a v2 async wait or status result has a handle in state.
func hasAsyncState(out, state string) bool {
	for _, match := range asyncSectionHeader.FindAllStringSubmatch(out, -1) {
		if match[1] == state {
			return true
		}
	}
	return false
}

// asyncListLine matches a handle line of a v2 async list result: "<id> <state> <kind>...".
var asyncListLine = regexp.MustCompile(`(?m)^\S+_[0-9a-f]+ (\w+) `)

// asyncListStates counts the handles of a v2 async list result in state.
func asyncListStates(list, state string) int {
	count := 0
	for _, match := range asyncListLine.FindAllStringSubmatch(list, -1) {
		if match[1] == state {
			count++
		}
	}
	return count
}
