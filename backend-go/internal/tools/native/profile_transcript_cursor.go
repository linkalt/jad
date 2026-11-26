package native

import (
	"encoding/base64"
	"encoding/json"
	"math"
)

const (
	ptModeList = "list"
	ptModeGet  = "get"
)

// profileTranscriptCursor is the whole state of a next page, so the cursor is used alone: where
// to read (profile, sub-agent run, source), the filters, the position and what the files were (identity). A list
// continues with the parts before BeforeTurn.BeforePart; get_part continues Offset bytes into its
// text. Parts, Search, TurnParts and GetParts are the arguments of the call that made it.
type profileTranscriptCursor struct {
	Version    int      `json:"v"`
	Profile    string   `json:"p,omitempty"`
	Subagent   string   `json:"sa,omitempty"`
	Source     string   `json:"s,omitempty"`
	Mode       string   `json:"m"`
	Identity   string   `json:"i"`
	BeforeTurn int64    `json:"bt,omitempty"`
	BeforePart int64    `json:"bp,omitempty"`
	Parts      []string `json:"pt,omitempty"`
	Search     []string `json:"q,omitempty"`
	TurnParts  []string `json:"tp,omitempty"`
	GetParts   []string `json:"gp,omitempty"`
	Offset     int64    `json:"bo,omitempty"`
}

func encodeProfileTranscriptCursor(cursor profileTranscriptCursor) string {
	raw, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeProfileTranscriptCursor(text string) (profileTranscriptCursor, bool) {
	var cursor profileTranscriptCursor
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil || json.Unmarshal(raw, &cursor) != nil {
		return profileTranscriptCursor{}, false
	}
	valid := cursor.Version == 1 && (cursor.Mode == ptModeList || cursor.Mode == ptModeGet) &&
		cursor.BeforeTurn >= 0 && cursor.BeforePart >= 0 && cursor.Offset >= 0
	if cursor.Mode == ptModeGet {
		valid = valid && len(cursor.GetParts) > 0
	}
	return cursor, valid
}

// maxProfileTranscriptCursor is the cursor with the largest position, which a result reserves
// room for before it knows where its page ends.
func maxProfileTranscriptCursor(cursor profileTranscriptCursor) string {
	cursor.BeforeTurn, cursor.BeforePart, cursor.Offset = math.MaxInt64, math.MaxInt64, math.MaxInt64
	return encodeProfileTranscriptCursor(cursor)
}
