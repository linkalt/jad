package geminiadapter

import (
	"bytes"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Interaction is the part of an Interactions Interaction resource the adapter reads. It is
// filled by decodeInteraction, which matches field names exactly.
type Interaction struct {
	ID      string
	Status  string
	Model   string
	Created string
	// Steps is nil when the steps field is missing or invalid (see StepsInvalid); an empty
	// list is not nil.
	Steps []json.RawMessage
	// StepsInvalid is set when the steps field is there but null or not a list: the output
	// is then neither given nor left out.
	StepsInvalid bool
	Usage        json.RawMessage
	Errors       []InteractionError
}

// InteractionError is one diagnostic of an interaction: a URI naming the error type and a
// message.
type InteractionError struct {
	Code    string
	Message string
}

// Response is a Responses response object, the final snapshot of one interaction.
type Response struct {
	ID                string             `json:"id"`
	Object            string             `json:"object"`
	CreatedAt         int64              `json:"created_at"`
	Status            string             `json:"status"`
	Model             string             `json:"model"`
	Output            []OutputItem       `json:"output"`
	Usage             *Usage             `json:"usage,omitempty"`
	IncompleteDetails *IncompleteDetails `json:"incomplete_details"`
	Error             *ResponseError     `json:"error"`
}

// IncompleteDetails says why a response is incomplete. The Interactions API reports no
// reason, so the adapter leaves it nil.
type IncompleteDetails struct {
	Reason string `json:"reason"`
}

// ResponseError is the error of a failed response.
type ResponseError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Usage is a Responses usage object.
type Usage struct {
	InputTokens         int64               `json:"input_tokens"`
	InputTokensDetails  InputTokensDetails  `json:"input_tokens_details"`
	OutputTokens        int64               `json:"output_tokens"`
	OutputTokensDetails OutputTokensDetails `json:"output_tokens_details"`
	TotalTokens         int64               `json:"total_tokens"`
}

// InputTokensDetails is the cached part of the input tokens.
type InputTokensDetails struct {
	CachedTokens int64 `json:"cached_tokens"`
}

// OutputTokensDetails is the reasoning part of the output tokens.
type OutputTokensDetails struct {
	ReasoningTokens int64 `json:"reasoning_tokens"`
}

// maxDiagnosticBytes bounds the provider diagnostics a failed response's message repeats,
// all of them together, so a large error list does not become a large message.
const maxDiagnosticBytes = 1024

// Interaction statuses.
const (
	interactionInProgress           = "in_progress"
	interactionRequiresAction       = "requires_action"
	interactionCompleted            = "completed"
	interactionFailed               = "failed"
	interactionCancelled            = "cancelled"
	interactionIncomplete           = "incomplete"
	interactionBudgetExceeded       = "budget_exceeded"
	interactionRequiresContinuation = "requires_continuation"
)

// ConvertInteraction turns the final Interaction of a CreateModelInteraction reply into
// the Responses response for request (the translated request it answers). now is the
// creation time used when the interaction has no valid one.
//
// The output is the interaction's steps after the echoed request input (see echoedInput);
// a reply that has only its own steps is taken as it is. A failed, cancelled or
// requires_continuation interaction is a failed response without output; any other final
// status needs the steps field (an empty list is an empty answer). A status that is not final
// (in_progress, or one the adapter does not know) or output that cannot be converted
// faithfully is an *OutputError, never a completed response. So is an interaction without
// an id, and a completed or requires_action one with a function_call that names a
// function outside request.AllowedFunctions.
func ConvertInteraction(request *Request, body []byte, now time.Time) (*Response, error) {
	interaction, err := decodeInteraction(body)
	if err != nil {
		return nil, err
	}
	if interaction.ID == "" {
		// The response id comes from it; a made-up one would repeat across responses.
		return nil, badOutput("interaction has no id")
	}
	response := newResponse(interaction, request.Model, now)
	usage, err := convertUsage(interaction.Usage)
	if err != nil {
		return nil, err
	}
	response.Usage = usage
	if failure, final := failureFor(interaction.Status, interaction.Errors, request.apiKey); failure != nil {
		response.Status, response.Error = statusFailed, failure
		return response, nil
	} else if !final {
		return nil, badOutput("interaction status is not a final status")
	}
	if interaction.StepsInvalid {
		return nil, badOutput("interaction has steps that are not a list")
	}
	if interaction.Steps == nil {
		// Without steps the output is unknown; an empty output would pass for an empty answer.
		return nil, badOutput("interaction has no steps")
	}
	items, calls, err := convertOutput(response.ID, request.Steps, interaction.Steps)
	if err != nil {
		return nil, err
	}
	if interaction.Status == interactionCompleted || interaction.Status == interactionRequiresAction {
		// These are the statuses whose calls run; one call the request did not offer makes
		// the whole reply unusable, not just that call.
		if err := checkCalls(items, request.AllowedFunctions); err != nil {
			return nil, err
		}
	}
	finishResponse(response, interaction.Status, items, calls)
	return response, nil
}

// decodeInteraction reads the Interaction fields the adapter uses. Names are matched
// exactly, unlike encoding/json, so a field such as "STATUS" is an ignored extra and never
// stands in for "status"; a repeated field is an error.
func decodeInteraction(body []byte) (*Interaction, error) {
	fields, err := decodeObject(bytes.TrimSpace(body))
	if err != nil {
		return nil, badOutput("interaction is not a valid JSON object without duplicate fields")
	}
	interaction := &Interaction{Usage: fields["usage"]}
	for name, target := range map[string]*string{"id": &interaction.ID, "status": &interaction.Status,
		"model": &interaction.Model, "created": &interaction.Created} {
		if *target, err = stringField(fields, name); err != nil {
			return nil, badOutput("interaction fields have unexpected types")
		}
	}
	// Steps are read here but judged by the status: a failed interaction is a failure
	// whatever its steps are.
	if raw, given := fields["steps"]; given {
		interaction.StepsInvalid = isAbsent(raw) || json.Unmarshal(raw, &interaction.Steps) != nil
		if interaction.StepsInvalid {
			interaction.Steps = nil
		}
	}
	if !isAbsent(fields["errors"]) {
		var entries []json.RawMessage
		if json.Unmarshal(fields["errors"], &entries) != nil {
			return nil, badOutput("interaction fields have unexpected types")
		}
		for _, entry := range entries {
			diagnostic, err := decodeObject(bytes.TrimSpace(entry))
			if err != nil {
				return nil, badOutput("interaction fields have unexpected types")
			}
			code, err := stringField(diagnostic, "code")
			if err != nil {
				return nil, badOutput("interaction fields have unexpected types")
			}
			message, err := stringField(diagnostic, "message")
			if err != nil {
				return nil, badOutput("interaction fields have unexpected types")
			}
			interaction.Errors = append(interaction.Errors, InteractionError{Code: code, Message: message})
		}
	}
	return interaction, nil
}

// checkCalls refuses output whose function_call items name a function outside allowed.
func checkCalls(items []OutputItem, allowed []string) error {
	for index, item := range items {
		if item.Type == itemFunctionCall && !slices.Contains(allowed, item.Name) {
			return badOutput("output item %d: function_call names a function, which the request does not offer", index)
		}
	}
	return nil
}

// newResponse starts the response of an interaction: its id, the model (the request's
// when the interaction names none) and its creation time (now when it has no valid one),
// with an empty output.
func newResponse(interaction *Interaction, requestModel string, now time.Time) *Response {
	model := interaction.Model
	if model == "" {
		model = requestModel
	}
	created := now
	if parsed, err := time.Parse(time.RFC3339, interaction.Created); err == nil {
		created = parsed
	}
	return &Response{
		ID: responseID(interaction.ID), Object: "response", CreatedAt: created.Unix(),
		Model: model, Output: []OutputItem{},
	}
}

// responseID turns an interaction id, which must not be empty, into a Responses id.
func responseID(interactionID string) string {
	return "resp_" + interactionID
}

// failureFor maps a status that ends an interaction without a usable result to the error
// of a failed response. final is false for a status that is not final at all. apiKey is
// withheld from the diagnostics the error repeats.
func failureFor(status string, errors []InteractionError, apiKey string) (failure *ResponseError, final bool) {
	switch status {
	case interactionCompleted, interactionRequiresAction, interactionIncomplete, interactionBudgetExceeded:
		return nil, true
	case interactionFailed:
		if isInputTooLong(errors) {
			return interactionFailure(codeContextOverflow, inputTooLongMessage, errors, apiKey), true
		}
		return interactionFailure("interaction_failed", "Gemini interaction failed", errors, apiKey), true
	case interactionCancelled:
		return interactionFailure("interaction_cancelled", "Gemini interaction was cancelled", errors, apiKey), true
	case interactionRequiresContinuation:
		return interactionFailure("interaction_requires_continuation",
			"Gemini interaction needs a continuation request, which the adapter does not send", errors, apiKey), true
	}
	return nil, false
}

// inputTooLongMessage is the message of a context_length_exceeded failure, before the
// provider's diagnostics.
const inputTooLongMessage = "Gemini input is longer than the model accepts"

// inputTooLongCodes are error codes that name an input longer than the model accepts,
// matched against the last path segment of a diagnostic code (a URI or a bare code).
var inputTooLongCodes = []string{"context_length_exceeded"}

// inputTooLongWording is Gemini's statement that one request's input is over the model's
// limit: "The input token count (2000000) exceeds the maximum number of tokens allowed
// (1048576)." notQuotaWording keeps a quota or rate limit worded alike from matching.
var (
	inputTooLongWording = regexp.MustCompile(`(?i)\binput token count\b[^.;]*\bexceeds the maximum number of tokens allowed\b`)
	notQuotaWording     = regexp.MustCompile(`(?i)quota|per[- ]minute|rate[- ]limit`)
)

// isInputTooLong reports whether provider diagnostics, as received and before any excerpt
// is cut, say that the input is longer than the model accepts: by an explicit code or by
// the wording of that error. A bare mention of input tokens or of a context window, a
// quota, a rate limit or an HTTP status alone does not. Callers apply it to the errors of
// a failed interaction and of an error event only; cancelled, continuation, incomplete and
// the adapter's own limits keep their codes.
func isInputTooLong(diagnostics []InteractionError) bool {
	for _, diagnostic := range diagnostics {
		code := strings.TrimSpace(diagnostic.Code)
		code = code[strings.LastIndex(code, "/")+1:]
		for _, want := range inputTooLongCodes {
			if strings.EqualFold(code, want) {
				return true
			}
		}
		if inputTooLongWording.MatchString(diagnostic.Message) && !notQuotaWording.MatchString(diagnostic.Message) {
			return true
		}
	}
	return false
}

// interactionFailure is a failed response's error: code and a message that adds an
// excerpt of the interaction's own diagnostics, if any, at most maxDiagnosticBytes of them
// in all. A cut excerpt ends with "..." and diagnostics after the cut are left out; no
// diagnostic is copied whole before it is cut. A code or message that contains apiKey (the
// caller's key, which a gateway may quote back) anywhere is replaced whole by withheldKey,
// so no part of the key is repeated; classification, such as isInputTooLong, reads the
// diagnostics as received.
func interactionFailure(code, message string, errors []InteractionError, apiKey string) *ResponseError {
	excerpt := ""
	for _, diagnostic := range errors {
		detail := diagnosticExcerpt(diagnostic.Message, apiKey)
		if codeText := diagnosticExcerpt(diagnostic.Code, apiKey); codeText != "" {
			detail = strings.TrimSpace(codeText + " " + detail)
		}
		if detail == "" {
			continue
		}
		if excerpt != "" {
			detail = "; " + detail
		}
		if len(excerpt)+len(detail) > maxDiagnosticBytes {
			excerpt = utf8Prefix(excerpt+detail, maxDiagnosticBytes-len("...")) + "..."
			break
		}
		excerpt += detail
	}
	if excerpt != "" {
		message += ": " + excerpt
	}
	return &ResponseError{Code: code, Message: message}
}

// withheldKey stands for a provider diagnostic field that contains the caller's API key.
const withheldKey = "[api key withheld]"

// diagnosticExcerpt is the part of one provider diagnostic field a failure may repeat:
// withheldKey when the field contains apiKey (a nonempty key) anywhere, else its trimmed
// UTF-8 prefix of at most maxDiagnosticBytes+1 bytes, which interactionFailure then cuts.
// It reads text without copying it.
func diagnosticExcerpt(text, apiKey string) string {
	if apiKey != "" && strings.Contains(text, apiKey) {
		return withheldKey
	}
	return strings.TrimSpace(utf8Prefix(strings.TrimSpace(text), maxDiagnosticBytes+1))
}

// utf8Prefix is the longest prefix of text of at most limit bytes that does not cut a
// character.
func utf8Prefix(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}

// finishResponse completes a response from the output items of an interaction that ended
// with status (one failureFor accepts) and has calls function calls among items.
//
// completed is completed. requires_action is the model waiting for function results: it
// is completed when there are calls to run, failed otherwise. incomplete (and the
// deprecated budget_exceeded) is incomplete, with every message and call item marked
// incomplete so no partial call runs; incomplete_details stays null, since the API reports
// no reason and none is made up.
func finishResponse(response *Response, status string, items []OutputItem, calls int) {
	response.Output = items
	switch status {
	case interactionRequiresAction:
		if calls == 0 {
			response.Status = statusFailed
			response.Error = &ResponseError{Code: "interaction_requires_action",
				Message: "Gemini interaction requires action but has no function call to run"}
			return
		}
		response.Status = statusCompleted
	case interactionIncomplete, interactionBudgetExceeded:
		response.Status = statusIncomplete
		for index := range items {
			if items[index].Type != itemReasoning {
				items[index].Status = statusIncomplete
			}
		}
	default:
		response.Status = statusCompleted
	}
}

// convertUsage maps an Interactions usage to a Responses usage; nil when no token count
// is reported (the cost is then unknown, not zero).
//
// Counts are copied as reported: total_input_tokens is input_tokens with
// total_cached_tokens as its cached part, total_output_tokens is output_tokens with
// total_thought_tokens as its reasoning part, so neither part is added again. The reported
// total_tokens is kept even when it differs from input plus output; without one, the total
// is the sum of the reported input and output, and a sum past the int64 range is an
// error. Tool-use tokens are not added anywhere. Field names are matched exactly.
func convertUsage(raw json.RawMessage) (*Usage, error) {
	if isAbsent(raw) {
		return nil, nil
	}
	fields, err := decodeObject(bytes.TrimSpace(raw))
	if err != nil {
		return nil, badOutput("interaction usage is not an object of token counts")
	}
	names := []string{"total_input_tokens", "total_cached_tokens", "total_output_tokens", "total_thought_tokens", "total_tokens"}
	counts := make(map[string]int64, len(names))
	for _, name := range names {
		if isAbsent(fields[name]) {
			continue
		}
		var count int64
		if json.Unmarshal(fields[name], &count) != nil {
			return nil, badOutput("interaction usage is not an object of token counts")
		}
		if count < 0 {
			return nil, badOutput("interaction usage has a negative token count")
		}
		counts[name] = count
	}
	if len(counts) == 0 {
		return nil, nil
	}
	usage := &Usage{
		InputTokens:         counts["total_input_tokens"],
		InputTokensDetails:  InputTokensDetails{CachedTokens: counts["total_cached_tokens"]},
		OutputTokens:        counts["total_output_tokens"],
		OutputTokensDetails: OutputTokensDetails{ReasoningTokens: counts["total_thought_tokens"]},
	}
	if total, reported := counts["total_tokens"]; reported {
		usage.TotalTokens = total
	} else if usage.TotalTokens = usage.InputTokens + usage.OutputTokens; usage.TotalTokens < 0 {
		return nil, badOutput("interaction usage token counts add up past the largest total")
	}
	return usage, nil
}
