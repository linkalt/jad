package native

import (
	"strings"

	"jad/backend-go/internal/tools"
)

// profileListHeader is the labelled lines that open a profile list: the session and where it is.
type profileListHeader struct {
	session string
	// label and value name the place: workspace "<id>" of a local session, remote "<binding>" of
	// a remote one.
	label, value string
}

func profileListHeaderLocal(list ProfileListResult) profileListHeader {
	return profileListHeader{session: list.Session, label: "workspace", value: list.Workspace}
}

// renderProfileList is the agent-facing result of a profile list: the header lines, then one line
// per profile that the filter keeps, in the order given. Every text is JSON-quoted, so no value
// breaks its line, and a status that is not one of the seven run states is null: the filter
// matches what is shown. A list with none is a note instead of lines. The head holds count (the
// profiles shown) and, with a filter, total (those listed before it).
func renderProfileList(header profileListHeader, entries []ProfileListEntry, filter filterExpr) tools.Result {
	var body strings.Builder
	profileInfoLine(&body, "session", profileInfoQuote(header.session))
	profileInfoLine(&body, header.label, profileInfoQuote(header.value))
	shown := 0
	for _, entry := range entries {
		status := profileListStatus(entry.Status)
		if !filter.MatchesFields(entry.Profile, profileListStatusText(status)) {
			continue
		}
		shown++
		body.WriteString(profileInfoQuote(entry.Profile))
		body.WriteString(" | status: ")
		body.WriteString(profileInfoStatus(status))
		body.WriteByte('\n')
	}
	switch {
	case len(entries) == 0:
		body.WriteString("(no profiles)\n")
	case shown == 0:
		body.WriteString("(no matching profiles)\n")
	}
	head := []tools.Information{{Key: "count", Value: shown}}
	if !filter.Empty() {
		head = append(head, tools.Information{Key: "total", Value: len(entries)})
	}
	return tools.Result{
		Body: strings.TrimSuffix(body.String(), "\n"),
		Head: head,
		Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK},
	}
}

// profileListStatus is status when it is one of the seven run states, else "": an untracked or
// unrecognized status, a peer's included, is shown and matched as null.
func profileListStatus(status string) string {
	if KnownProfileStatus(status) {
		return status
	}
	return ""
}

// profileListStatusText is the status as the filter sees it: the word shown, null when none.
func profileListStatusText(status string) string {
	if status == "" {
		return "null"
	}
	return status
}
