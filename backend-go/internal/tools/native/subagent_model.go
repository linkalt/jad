package native

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"jad/backend-go/internal/catalog"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// modelChoices lists the model IDs a call's model argument may name, sorted.
func modelChoices(models map[string]string) []string {
	ids := make([]string, 0, len(models))
	for id := range models {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// subagentModelText is the part of the tool description that names the models a call may
// pick; empty when model_choice is off.
func subagentModelText(settings sessionfs.NativeSubagentSettings) string {
	if !settings.ModelChoice || len(settings.ProfileModels) == 0 {
		return ""
	}
	return " Models for model: " + strings.Join(modelChoices(settings.ProfileModels), ", ") + "."
}

// optionalProperty is one schema line a tool offers only when a setting turns it on (the model
// argument with model_choice, the sandbox argument with sandbox_choice).
type optionalProperty struct {
	line string
	on   bool
}

// optionalPropertiesSchema is schema as the tool offers it: without each optional property that
// is off, which with all of them off is the schema the tool had before they existed. Each line
// must occur in schema exactly once.
func optionalPropertiesSchema(schema json.RawMessage, properties []optionalProperty) json.RawMessage {
	text := string(schema)
	for _, property := range properties {
		if strings.Count(text, property.line) != 1 {
			panic("optional property is not in the tool schema exactly once")
		}
		if !property.on {
			text = strings.Replace(text, property.line, "", 1)
		}
	}
	return json.RawMessage(text)
}

// callModel is the model a run call chooses and the models it may choose from. Without models
// that is the call's model among the calling profile's shared models (ProfileModels). With
// models, the profile's selectors ("<category>", "<category>/<name>", "*", optionally with a
// scope prefix) narrow those models, as a profile's models key narrows the catalog: an item
// that matches none of them, a repeated item and an empty list are refused. model must then be
// one of the selected models; without model the first selected ID in sorted order is chosen,
// at its default effort. The selectors are no fallback chain: one model runs. selected tells
// whether models narrowed the pool; problem is a refusal.
func callModel(arguments map[string]any, settings sessionfs.NativeSubagentSettings) (model string, pool map[string]string, selected bool, problem string) {
	model, _ = arguments["model"].(string)
	raw, selected := arguments["models"]
	if !selected {
		return model, settings.ProfileModels, false, ""
	}
	items, ok := raw.([]any)
	if !ok {
		return "", nil, true, "models must be an array of model selectors"
	}
	if len(items) == 0 {
		return "", nil, true, "models selects no model: name at least one selector, or leave models out"
	}
	texts := make([]string, 0, len(items))
	for index, item := range items {
		text, ok := item.(string)
		if !ok {
			return "", nil, true, fmt.Sprintf("models[%d] must be a string", index)
		}
		if slices.Contains(texts, text) {
			return "", nil, true, fmt.Sprintf("models[%d] repeats %q", index, text)
		}
		texts = append(texts, text)
	}
	offer := subagentModelOffer(settings)
	if offer.Len() == 0 {
		return "", nil, true, noSubagentModelChoice
	}
	selection, err := catalog.Of(texts...)
	if err != nil {
		return "", nil, true, "models: " + err.Error()
	}
	narrowed, err := offer.Narrow(selection)
	if err != nil {
		return "", nil, true, "models: " + err.Error()
	}
	if narrowed.Len() == 0 {
		return "", nil, true, "models selects none of the models this profile lists"
	}
	pool = make(map[string]string, narrowed.Len())
	for _, entry := range narrowed.Entries() {
		pool[entry.ID()] = entry.Path
	}
	if model == "" {
		model = modelChoices(pool)[0]
	}
	return model, pool, true, ""
}

// subagentModelOffer is the catalog a call's models selectors narrow: the loader's offer with
// its scopes, else (settings built in code) ProfileModels without scopes. Only offered entries
// are in it, so no selector reaches a model the profile does not offer to sub-agents.
func subagentModelOffer(settings sessionfs.NativeSubagentSettings) *catalog.Catalog {
	if settings.ProfileModelOffer != nil {
		return settings.ProfileModelOffer
	}
	entries := make([]catalog.Entry, 0, len(settings.ProfileModels))
	for id, path := range settings.ProfileModels {
		category, name, _ := strings.Cut(id, "/")
		entries = append(entries, catalog.Entry{Category: category, Name: name, Path: path})
	}
	return catalog.FromEntries("model", entries)
}

// noSubagentModelChoice is the refusal of a model choice where the calling profile offers none.
const noSubagentModelChoice = "This session offers no model choice for sub-agents"

// withCallModel is the agent with the model a call chose in place of its own. An absent model
// keeps the agent's model, which is the calling session's model when the agent names none. The
// model must be one of models, the calling profile's (or, with selected, the ones the call's
// models selected), optionally with @<effort> the model offers.
func withCallModel(agent sessionfs.NativeSubagentAgent, model string, models map[string]string, selected bool) (sessionfs.NativeSubagentAgent, string) {
	if model == "" {
		return agent, ""
	}
	id, effort, err := sessionfs.SplitModelEffort(model)
	if err != nil {
		return agent, err.Error()
	}
	path, ok := models[id]
	if !ok {
		if selected {
			return agent, fmt.Sprintf("Model %s is not one models selects", id)
		}
		if len(models) == 0 {
			return agent, noSubagentModelChoice
		}
		return agent, fmt.Sprintf("Model %s is not one this profile lists", id)
	}
	if err := sessionfs.CheckModelEffort(path, effort); err != nil {
		return agent, err.Error()
	}
	agent.Model, agent.ModelPath, agent.ReasoningEffort = model, path, effort
	return agent, ""
}

func modelUnavailable(callID, problem string, models map[string]string) tools.Result {
	choices := modelChoices(models)
	res := tools.ExecutionErrorResult(callID, tools.StatusInvalidInput, "model_unavailable", problem,
		tools.Information{Key: "available", Value: strings.Join(choices, ", ")})
	res.Msg = problem
	if len(choices) > 0 {
		res.Fix = map[string]any{"one_of": boundedChoices(choices, 20)}
	}
	return res
}
