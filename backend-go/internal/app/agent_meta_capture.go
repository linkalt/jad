package app

import (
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
	}
}

// requestedSettings are the settings requested for the initiating input of a profile run, from
// what is known before the run is prepared: the model selector the request named, or the
// profile's model_default when it named none (as written, "@<effort>" included), the effort
// selected with it (SessionConfig.ReasoningEffort; empty is not known, so a provider default is
// never recorded as selected) and the run mode. Nothing is read or resolved for it.
func requestedSettings(config sessionfs.SessionConfig, requestedModel string, plan bool) *transcript.SettingsMeta {
	modelRef := requestedModel
	if modelRef == "" {
		modelRef = config.ModelDefault
	}
	return &transcript.SettingsMeta{
		Scope:           transcript.MetaScopeRequested,
		ModelRef:        modelRef,
		ReasoningEffort: config.ReasoningEffort,
		Mode:            runMode(plan),
	}
}

// childRequestedSettings are the requested settings of a sub-agent's task. An agent that names
// its model records the model as written only when it is a catalog model ID (catalogIDs: the
// session uses the layout, where resolveSubagentModels read such a value as an ID); a model
// file path is left out rather than shown as a selector. An agent without a model of its own
// runs the caller's model with the caller's selected effort, whose selector is not known here,
// so only that effort is recorded. A child run is never a plan-mode run.
func childRequestedSettings(base sessionfs.SessionConfig, agent sessionfs.NativeSubagentAgent, catalogIDs bool) *transcript.SettingsMeta {
	settings := &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ReasoningEffort: base.ReasoningEffort, Mode: transcript.MetaModeNormal}
	if agent.ModelPath != "" {
		settings.ReasoningEffort = agent.ReasoningEffort
		if catalogIDs && agent.Model != "" && !strings.HasSuffix(agent.Model, ".json") {
			settings.ModelRef = agent.Model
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
