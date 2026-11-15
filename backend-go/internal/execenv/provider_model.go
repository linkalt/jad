package execenv

import (
	"bytes"
	"encoding/json"
	"slices"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// modelProvider exports the answering model (primary or fallback), its base file, resolved
// snapshot, reasoning effort, and configured primary file when a fallback answered (design §5.6).
type modelProvider struct{}

func (modelProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "model",
		Variables: []VarSpec{
			{Name: "JAD_MODEL_FILE", Kind: VarPath, ManifestKey: "file", Description: "Model file that answered the response containing this exec call, fallback included."},
			{Name: "JAD_MODEL_BASE_FILE", Kind: VarPath, ManifestKey: "base_file", Description: "Base file of an own model; unset when there is none."},
			{Name: "JAD_MODEL_RESOLVED_FILE", Kind: VarSnapshot, ManifestKey: "resolved_snapshot", Description: "Snapshot of the merged model in force (api_key_env name only)."},
			{Name: "JAD_REASONING_EFFORT", Kind: VarValue, Description: "Reasoning effort in force (for example high); unset when none."},
			{Name: "JAD_MODEL_CONFIGURED_FILE", Kind: VarPath, ManifestKey: "-", Description: "Primary model file configured for the run; set only when a fallback answered."},
		},
	}
}

type modelSnapshot struct {
	Alias            string                  `json:"alias,omitempty"`
	File             string                  `json:"file,omitempty"`
	BaseFile         string                  `json:"base_file,omitempty"`
	Provider         string                  `json:"provider,omitempty"`
	Model            string                  `json:"model,omitempty"`
	API              string                  `json:"api,omitempty"`
	BaseURL          string                  `json:"base_url,omitempty"`
	APIKeyEnv        string                  `json:"api_key_env,omitempty"`
	Request          json.RawMessage         `json:"request,omitempty"`
	Efforts          []string                `json:"efforts,omitempty"`
	Effort           string                  `json:"effort,omitempty"`
	HostedTools      []json.RawMessage       `json:"hosted_tools,omitempty"`
	ProtocolSettings json.RawMessage         `json:"protocol_settings,omitempty"`
	PromptCacheKey   string                  `json:"prompt_cache_key,omitempty"`
	Pricing          *sessionfs.ModelPricing `json:"pricing,omitempty"`
}

func (modelProvider) Build(src Source, out *Builder) error {
	var configured tools.ModelInfo
	if src.Run != nil {
		configured = src.Run.Model
	}
	answering := configured
	fallback := false
	if src.Round != nil && src.Round.Answer != nil {
		answering = *src.Round.Answer
		fallback = true
	}

	effort := answering.Effort
	if effort == "" {
		effort = answering.Resolved.Effort
	}

	if !fallback && !modelInfoPresent(answering, effort) {
		return nil
	}

	if answering.Alias != "" {
		out.Manifest("alias", answering.Alias)
	}
	out.Path("JAD_MODEL_FILE", answering.File)
	out.Path("JAD_MODEL_BASE_FILE", answering.BaseFile)
	out.Value("JAD_REASONING_EFFORT", effort)
	if effort != "" {
		out.Manifest("effort", effort)
	}
	out.Manifest("fallback", fallback)

	if fallback {
		conf := make(map[string]any, 2)
		if configured.Alias != "" {
			conf["alias"] = configured.Alias
		}
		if entry, ok := out.Path("JAD_MODEL_CONFIGURED_FILE", configured.File); ok {
			conf["file"] = entry
		}
		if len(conf) > 0 {
			out.Manifest("configured", conf)
		}
	}

	snap := buildModelSnapshot(answering, effort)
	out.Snapshot("JAD_MODEL_RESOLVED_FILE", "model.json", func() ([]byte, error) {
		raw, err := json.Marshal(snap)
		if err != nil {
			return nil, err
		}
		return src.RedactJSON(raw)
	})
	return nil
}

func modelInfoPresent(m tools.ModelInfo, effort string) bool {
	return m.Alias != "" ||
		m.File != "" ||
		m.BaseFile != "" ||
		effort != "" ||
		m.Resolved.Provider != "" ||
		m.Resolved.Name != "" ||
		m.Resolved.API != "" ||
		m.Resolved.BaseURL != "" ||
		m.Resolved.APIKeyEnv != "" ||
		len(bytes.TrimSpace(m.Resolved.Request)) > 0 ||
		len(m.Resolved.Efforts) > 0 ||
		len(m.Resolved.HostedTools) > 0 ||
		len(bytes.TrimSpace(m.Resolved.ProtocolSettings)) > 0 ||
		m.Resolved.PromptCacheKey != "" ||
		m.Resolved.Pricing != nil
}

func buildModelSnapshot(m tools.ModelInfo, effort string) modelSnapshot {
	snap := modelSnapshot{
		Alias:            m.Alias,
		File:             m.File,
		BaseFile:         m.BaseFile,
		Provider:         m.Resolved.Provider,
		Model:            m.Resolved.Name,
		API:              m.Resolved.API,
		BaseURL:          m.Resolved.BaseURL,
		APIKeyEnv:        m.Resolved.APIKeyEnv,
		Request:          cloneRawMessage(m.Resolved.Request),
		Efforts:          slices.Clone(m.Resolved.Efforts),
		Effort:           effort,
		HostedTools:      cloneRawSlice(m.Resolved.HostedTools),
		ProtocolSettings: cloneRawMessage(m.Resolved.ProtocolSettings),
		PromptCacheKey:   m.Resolved.PromptCacheKey,
	}
	if m.Resolved.Pricing != nil {
		p := *m.Resolved.Pricing
		snap.Pricing = &p
	}
	return snap
}

func cloneRawMessage(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	return slices.Clone(trimmed)
}

func cloneRawSlice(items []json.RawMessage) []json.RawMessage {
	if len(items) == 0 {
		return nil
	}
	out := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		if cloned := cloneRawMessage(item); len(cloned) > 0 {
			out = append(out, cloned)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
