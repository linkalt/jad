package execenv

// runProvider exports the facts of the run that have no file (design §5.9) and the jad
// executable. They come from the call, so they are reported even when the run has no RunInfo.
type runProvider struct{}

func (runProvider) Spec() ProviderSpec {
	return ProviderSpec{
		Section: "run",
		Variables: []VarSpec{
			{Name: "JAD_AGENT_KIND", Kind: VarValue, Description: "profile, or subagent when the call runs inside a sub-agent. A delegated profile run is a profile."},
			{Name: "JAD_PLAN_MODE", Kind: VarValue, Description: "1 when the owning run is in plan mode, otherwise 0; captured before exec's read_only normalization."},
			{Name: "JAD_EXECUTABLE", Kind: VarPath, ManifestKey: "executable", Description: "The running jad binary, for helpers that call `jad` subcommands; unset when unknown or not readable under the sandbox."},
		},
	}
}

func (runProvider) Build(src Source, out *Builder) error {
	kind := agentKind(src)
	out.Value("JAD_AGENT_KIND", kind)
	out.Manifest("kind", kind)

	plan := "0"
	if src.OwnerPlanMode {
		plan = "1"
	}
	out.Value("JAD_PLAN_MODE", plan)
	out.Manifest("plan_mode", src.OwnerPlanMode)

	out.Path("JAD_EXECUTABLE", src.Executable)
	return nil
}
