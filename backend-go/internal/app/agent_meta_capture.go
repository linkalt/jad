package app

import (
	"slices"
	"strings"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/transcript"
)

// metadataPreferences is the complete choice of the run's owner (persistence.meta of its own
// loaded settings) about the optional __agent_meta of the user records its run writes. The
// transcript stores are opened metadata-neutral (Resolver.sharedStore, openEphemeralStore), so
// two profiles sharing one transcript each write with their own choice and neither inherits the
// other's; a run hands this value to every write of its user records (the initiating input, and
// through session.RunOptions.Metadata its steering and stop-hook messages).
func metadataPreferences(meta sessionfs.PersistenceMeta) transcript.MetadataPreferences {
	return transcript.MetadataPreferences{
		UserTimestamp: meta.UserTimestamp,
		TurnSettings:  meta.TurnSettings,
		UIHints:       meta.UIHints,
		MaxBytes:      meta.MaxBytes,
		ToolResults:   meta.ToolResults,
	}
}

// requestedSettings are the settings requested for the initiating input of a profile run, from
// what is known before the run is prepared: the model selector the request named, or the
// profile's model_default when it named none, recorded without a selected "@<effort>" suffix
// (the effort is a separate fact), the effort selected with it (SessionConfig.ReasoningEffort;
// empty is not known, so a provider default is never recorded as selected) and the run mode.
// Nothing is read or resolved for it.
//
// A selector that exactly matches an allowed model is that model's identity and is kept as
// written when the request named it (the resolver reads an exact match before any suffix). A
// default that matches exactly is kept only when no effort was selected: a configured
// model_default is always split, so a selected effort means its suffix is real.
func requestedSettings(config sessionfs.SessionConfig, requestedModel string, plan bool) *transcript.SettingsMeta {
	reference, literal := requestedModel, slices.Contains(config.Models, requestedModel)
	if reference == "" {
		reference = config.ModelDefault
		literal = config.ReasoningEffort == "" && slices.Contains(config.Models, reference)
	}
	return &transcript.SettingsMeta{
		Scope:           transcript.MetaScopeRequested,
		ModelRef:        modelIdentity(reference, literal),
		ReasoningEffort: config.ReasoningEffort,
		Mode:            runMode(plan),
	}
}

// preparedSettings offers the locked primary selection of a run for its initiating input, from
// the model configuration the run was loaded with: the provider and the model ID of the primary
// model, the effort only when the request selected one (Model.Effort is empty for a provider
// default, which is never recorded as chosen), and the selector and mode of the requested
// settings. It says what the run was dispatched with first, not which model answered (a fallback
// may). The transcript admits it whole or not at all and then writes the requested settings
// instead, so a provider or model identifier the writer refuses never changes the record.
func preparedSettings(requested *transcript.SettingsMeta, loaded sessionfs.SessionConfig) *transcript.SettingsMeta {
	return &transcript.SettingsMeta{
		Scope:           transcript.MetaScopePreparedPrimary,
		ModelRef:        requested.ModelRef,
		ReasoningEffort: loaded.Model.Effort,
		Mode:            requested.Mode,
		Provider:        loaded.Model.Provider,
		Model:           loaded.Model.Name,
	}
}

// modelIdentity is the reference without its selected effort suffix, or as written when it is a
// literal identity. A reference that cannot be parsed is left out (empty), never an error.
func modelIdentity(reference string, literal bool) string {
	if literal || reference == "" {
		return reference
	}
	id, _, err := sessionfs.SplitModelEffort(reference)
	if err != nil {
		return ""
	}
	return id
}

// childRequestedSettings are the requested settings of a sub-agent's task. An agent that names
// its model records the model's ID, without a selected effort suffix, only when it is a catalog
// model ID (catalogIDs: the session uses the layout, where resolveSubagentModels read such a
// value as an ID); a model file path is left out rather than shown as a selector. An agent
// without a model of its own runs the caller's model with the caller's selected effort, whose
// selector is not known here, so only that effort is recorded. A child run is never a plan-mode run.
func childRequestedSettings(base sessionfs.SessionConfig, agent sessionfs.NativeSubagentAgent, catalogIDs bool) *transcript.SettingsMeta {
	settings := &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ReasoningEffort: base.ReasoningEffort, Mode: transcript.MetaModeNormal}
	if agent.ModelPath != "" {
		settings.ReasoningEffort = agent.ReasoningEffort
		if catalogIDs && agent.Model != "" && !strings.HasSuffix(agent.Model, ".json") {
			settings.ModelRef = modelIdentity(agent.Model, false)
		}
	}
	return settings
}

func runMode(plan bool) transcript.MetaMode {
	if plan {
		return transcript.MetaModePlan
	}
	return transcript.MetaModeNormal
}
