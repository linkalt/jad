package execenv

import "slices"

// promptProvider exports the prompt documents and project instruction files in join order,
// inline instructions in the manifest, and the exact system prompt text sent this round
// (design §5.8).
type promptProvider struct{}

func (promptProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "prompt",
		Variables: []VarSpec{
			{Name: "JAD_PROMPT_FILES", Kind: VarPathList, ManifestKey: "files", Description: "Prompt documents and project instruction files in join order."},
			{Name: "JAD_SYSTEM_PROMPT_FILE", Kind: VarSnapshot, ManifestKey: "snapshot", Description: "Snapshot of the exact system prompt text sent this round."},
		},
	}
}

func (promptProvider) Build(src Source, out *Builder) error {
	if src.Run != nil {
		if src.Run.Instructions != "" {
			out.Manifest("instructions", src.Run.Instructions)
		}
		if len(src.Run.PromptFiles) > 0 {
			out.PathList("JAD_PROMPT_FILES", slices.Clone(src.Run.PromptFiles))
		}
	}
	if src.Round != nil {
		promptText := src.Round.PromptText
		out.Snapshot("JAD_SYSTEM_PROMPT_FILE", "system_prompt.txt", func() ([]byte, error) {
			return []byte(promptText), nil
		})
	}
	return nil
}
