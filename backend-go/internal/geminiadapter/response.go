package geminiadapter

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// Interaction is the part of an Interactions Interaction resource the adapter reads.
type Interaction struct {
	ID      string             `json:"id"`
	Status  string             `json:"status"`
	Model   string             `json:"model"`
	Created string             `json:"created"`
	Steps   []json.RawMessage  `json:"steps"`
	Usage   json.RawMessage    `json:"usage"`
	Errors  []InteractionError `json:"errors"`
}

// InteractionError is one diagnostic of an interaction: a URI naming the error type and a
// message.
type InteractionError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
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

// interactionUsage is the part of an Interactions Usage the adapter reads; a nil count was
// not reported.
type interactionUsage struct {
	TotalInputTokens   *int64 `json:"total_input_tokens"`
	TotalCachedTokens  *int64 `json:"total_cached_tokens"`
	TotalOutputTokens  *int64 `json:"total_output_tokens"`
	TotalThoughtTokens *int64 `json:"total_thought_tokens"`
	TotalTokens        *int64 `json:"total_tokens"`
}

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
// faithfully is an *OutputError, never a completed response.
func ConvertInteraction(request *Request, body []byte, now time.Time) (*Response, error) {
	trimmed := bytes.TrimSpace(body)
	if _, err := decodeObject(trimmed); err != nil {
		return nil, badOutput("interaction is not a valid JSON object without duplicate fields")
	}
	var interaction Interaction
	if err := json.Unmarshal(trimmed, &interaction); err != nil {
		return nil, badOutput("interaction fields have unexpected types")
	}
	response := newResponse(&interaction, request.Model, now)
	usage, err := convertUsage(interaction.Usage)
	if err != nil {
		return nil, err
	}
	response.Usage = usage
	if failure, final := failureFor(interaction.Status, interaction.Errors); failure != nil {
		response.Status, response.Error = statusFailed, failure
		return response, nil
	} else if !final {
		return nil, badOutput("interaction status %s is not a final status", quoted(interaction.Status))
	}
	if interaction.Steps == nil {
		// Without steps the output is unknown; an empty output would pass for an empty answer.
		return nil, badOutput("interaction with status %s has no steps", quoted(interaction.Status))
	}
	items, calls, err := convertOutput(response.ID, request.Steps, interaction.Steps)
	if err != nil {
		return nil, err
	}
	finishResponse(response, interaction.Status, items, calls)
	return response, nil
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

// responseID turns an interaction id into a Responses id.
func responseID(interactionID string) string {
	if interactionID == "" {
		return "resp_gemini"
	}
	return "resp_" + interactionID
}

// failureFor maps a status that ends an interaction without a usable result to the error
// of a failed response. final is false for a status that is not final at all.
func failureFor(status string, errors []InteractionError) (failure *ResponseError, final bool) {
	switch status {
	case interactionCompleted, interactionRequiresAction, interactionIncomplete, interactionBudgetExceeded:
		return nil, true
	case interactionFailed:
		return interactionFailure("interaction_failed", "Gemini interaction failed", errors), true
	case interactionCancelled:
		return interactionFailure("interaction_cancelled", "Gemini interaction was cancelled", errors), true
	case interactionRequiresContinuation:
		return interactionFailure("interaction_requires_continuation",
			"Gemini interaction needs a continuation request, which the adapter does not send", errors), true
	}
	return nil, false
}

// interactionFailure is a failed response's error: code and a message that adds the
// interaction's own diagnostics, if any.
func interactionFailure(code, message string, errors []InteractionError) *ResponseError {
	details := make([]string, 0, len(errors))
	for _, diagnostic := range errors {
		detail := strings.TrimSpace(diagnostic.Message)
		if diagnostic.Code != "" {
			detail = strings.TrimSpace(diagnostic.Code + " " + detail)
		}
		if detail != "" {
			details = append(details, detail)
		}
	}
	if len(details) > 0 {
		message += ": " + strings.Join(details, "; ")
	}
	return &ResponseError{Code: code, Message: message}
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
// is the sum of the reported input and output. Tool-use tokens are not added anywhere.
func convertUsage(raw json.RawMessage) (*Usage, error) {
	if isAbsent(raw) {
		return nil, nil
	}
	var reported interactionUsage
	if err := json.Unmarshal(raw, &reported); err != nil {
		return nil, badOutput("interaction usage is not an object of token counts")
	}
	counts := []*int64{reported.TotalInputTokens, reported.TotalCachedTokens, reported.TotalOutputTokens,
		reported.TotalThoughtTokens, reported.TotalTokens}
	found := false
	for _, count := range counts {
		if count != nil {
			if *count < 0 {
				return nil, badOutput("interaction usage has a negative token count")
			}
			found = true
		}
	}
	if !found {
		return nil, nil
	}
	value := func(count *int64) int64 {
		if count == nil {
			return 0
		}
		return *count
	}
	usage := &Usage{
		InputTokens:         value(reported.TotalInputTokens),
		InputTokensDetails:  InputTokensDetails{CachedTokens: value(reported.TotalCachedTokens)},
		OutputTokens:        value(reported.TotalOutputTokens),
		OutputTokensDetails: OutputTokensDetails{ReasoningTokens: value(reported.TotalThoughtTokens)},
	}
	usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	if reported.TotalTokens != nil {
		usage.TotalTokens = *reported.TotalTokens
	}
	return usage, nil
}
