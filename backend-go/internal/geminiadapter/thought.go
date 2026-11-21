package geminiadapter

import (
	"encoding/json"
	"io"
	"strings"
)

// A Responses reasoning item has no field for a Gemini thought signature, which the API
// wants back with the thought when a tool round is replayed. The signature travels in the
// item's encrypted_content, which the caller stores and replays without reading. The
// encoding is a transport format, not encryption: ThoughtTag, then a JSON document.
//
// Only content that carries the tag and passes validation is trusted on replay; anything
// else (another provider's blob, a damaged copy, no content) is "not ours" and yields no
// thought, so a foreign reasoning item can never put a signature on a Gemini request.

// ThoughtTag opens every encrypted_content value this adapter writes. The version is part
// of the tag so a later format cannot be mistaken for this one.
const ThoughtTag = "gemini-interactions.thoughts.v1:"

// Thought is the replayable part of one Gemini thought step. Signature is empty for a
// thought the model returned without one; such a thought is kept for the record but is
// never replayed, and no signature is made up for it.
type Thought struct {
	Signature string    `json:"signature,omitempty"`
	Summary   []Content `json:"summary,omitempty"`
}

type thoughtPayload struct {
	Thoughts []Thought `json:"thoughts"`
}

// EncodeThoughts packs thoughts, in order, into an encrypted_content value. It returns ""
// when no thought has a signature: nothing could be replayed, so the item carries no
// payload (its visible summary stays in the Responses item). Summary content is limited
// to non-empty text.
func EncodeThoughts(thoughts []Thought) string {
	signed := false
	payload := thoughtPayload{Thoughts: make([]Thought, 0, len(thoughts))}
	for _, thought := range thoughts {
		signed = signed || thought.Signature != ""
		payload.Thoughts = append(payload.Thoughts, Thought{Signature: thought.Signature, Summary: textSummary(thought.Summary)})
	}
	if !signed {
		return ""
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	return ThoughtTag + string(encoded)
}

// DecodeThoughts is the inverse. ok is false for content that is not a valid value of
// this adapter's own encoding; thoughts are then nil. Valid content has at least one
// thought and carries no unknown field, no content besides text in a summary, and no
// trailing data.
func DecodeThoughts(encrypted string) (thoughts []Thought, ok bool) {
	body, found := strings.CutPrefix(encrypted, ThoughtTag)
	if !found {
		return nil, false
	}
	decoder := json.NewDecoder(strings.NewReader(body))
	decoder.DisallowUnknownFields()
	var payload thoughtPayload
	if err := decoder.Decode(&payload); err != nil || len(payload.Thoughts) == 0 {
		return nil, false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, false
	}
	for _, thought := range payload.Thoughts {
		for _, content := range thought.Summary {
			if content.Type != "text" || content.Text == "" || content.Data != "" || content.URI != "" || content.MimeType != "" {
				return nil, false
			}
		}
	}
	return payload.Thoughts, true
}

// textSummary keeps the non-empty text blocks of a summary.
func textSummary(summary []Content) []Content {
	var kept []Content
	for _, content := range summary {
		if content.Type == "text" && content.Text != "" {
			kept = append(kept, Content{Type: "text", Text: content.Text})
		}
	}
	return kept
}

// replayThoughtSteps returns the thought steps for a reasoning item's encrypted_content:
// one per signed thought, in order. Unsigned thoughts and content that is not valid
// Gemini-tagged data yield none.
func replayThoughtSteps(encrypted string) []Step {
	thoughts, ok := DecodeThoughts(encrypted)
	if !ok {
		return nil
	}
	var steps []Step
	for _, thought := range thoughts {
		if thought.Signature == "" {
			continue
		}
		steps = append(steps, Step{Type: stepThought, Signature: thought.Signature, Summary: thought.Summary})
	}
	return steps
}
